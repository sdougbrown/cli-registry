// Command cli-registry-mcp exposes a cli-registry as an MCP server.
//
// Two transports:
//
//	stdio  — on-demand (a harness spawns it)
//	http   — Streamable HTTP daemon (Claude/opencode point url: at it)
//
// The daemon watches the registry and, on change, re-registers the tool set
// and emits notifications/tools/list_changed so connected clients re-enumerate
// without a restart. Each call snapshots the current registry for race safety.
//
// A manifest's availability rules decide which tools are offered. The consumer
// supplies the conditions it declares as -availability name=value. An entry the
// rules leave unavailable is never registered, so the model cannot see it. A
// call to it is refused. The reason goes to stderr, the only place a client can
// learn why a tool is missing.
//
// Security (http): binds to a loopback addr by default, requires a bearer token
// (CLI_REGISTRY_TOKEN token or -token) when set, and enforces Host/Origin checks.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sdougbrown/cli-registry"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	var transport, addr, token string
	var regs, availabilityFlags stringList
	fs := flag.NewFlagSet("cli-registry-mcp", flag.ContinueOnError)
	fs.StringVar(&transport, "transport", "stdio", "stdio or http")
	fs.StringVar(&addr, "addr", "127.0.0.1:9100", "listen address (http transport)")
	fs.StringVar(&token, "token", "", "bearer token for http (or CLI_REGISTRY_TOKEN)")
	fs.Var(&regs, "registry", "registry file or dir, or - for stdin (repeatable)")
	fs.Var(&availabilityFlags, "availability", "availability condition input name=value (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 1
	}
	paths := append([]string{}, regs...)
	if env := os.Getenv("CLI_REGISTRY"); env != "" {
		paths = append(paths, filepath.SplitList(env)...)
	}
	if len(paths) == 0 {
		fmt.Fprintln(os.Stderr, "cli-registry-mcp: no registry paths (use -registry or CLI_REGISTRY)")
		return 1
	}
	// On stdio, stdin is the MCP protocol stream, so a manifest cannot also be
	// read from it. Refuse rather than block waiting for protocol input to end.
	if transport == "stdio" {
		for _, p := range paths {
			if p == "-" {
				fmt.Fprintln(os.Stderr, "cli-registry-mcp: - reads a manifest from stdin, but stdin carries the MCP protocol on the stdio transport; use -transport http")
				return 1
			}
		}
	}
	if token == "" {
		token = os.Getenv("CLI_REGISTRY_TOKEN")
	}

	sources, err := sourcesFromPaths(paths)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cli-registry-mcp:", err)
		return 1
	}

	// The declared condition types live in the manifests, so they load once
	// before the flags can be typed.
	loaded, err := cliregistry.LoadSources(sources...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cli-registry-mcp: load:", err)
		return 1
	}
	inputs, err := parseAvailability(availabilityFlags, loaded.AvailabilityInputs())
	if err != nil {
		fmt.Fprintln(os.Stderr, "cli-registry-mcp:", err)
		return 1
	}

	store := newStoreSources(sources, inputs, loaded.AvailabilityInputs())
	if _, err := store.adopt(loaded); err != nil {
		fmt.Fprintln(os.Stderr, "cli-registry-mcp:", err)
		return 1
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "cli-registry", Version: "dev"}, nil)
	store.apply(srv)

	switch transport {
	case "stdio":
		if err := srv.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			fmt.Fprintln(os.Stderr, "cli-registry-mcp:", err)
			return 1
		}
	case "http":
		handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true})
		go store.watch(srv)
		if err := http.ListenAndServe(addr, authHandler(limitRequestBody(handler), token)); err != nil {
			fmt.Fprintln(os.Stderr, "cli-registry-mcp:", err)
			return 1
		}
	default:
		fmt.Fprintf(os.Stderr, "cli-registry-mcp: unsupported transport %q\n", transport)
		return 1
	}
	return 0
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// sourcesFromPaths maps manifest paths to loader sources. A path of "-" reads
// one manifest from stdin and may appear only once. The bytes are read here,
// not streamed into the loader, because the daemon reloads the registry and a
// consumed stream cannot be read twice; stdin is a one-time snapshot while the
// other sources keep reloading.
func sourcesFromPaths(paths []string) ([]cliregistry.Source, error) {
	sources := make([]cliregistry.Source, 0, len(paths))
	stdin := false
	for _, p := range paths {
		if p != "-" {
			sources = append(sources, cliregistry.Source{Path: p})
			continue
		}
		if stdin {
			return nil, errors.New("registry path - (stdin) may appear only once")
		}
		stdin = true
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return nil, fmt.Errorf("read <stdin>: %w", err)
		}
		sources = append(sources, cliregistry.Source{Name: "<stdin>", Data: data})
	}
	return sources, nil
}

// parseAvailability types the -availability flags by the condition types the
// manifest declares. Every declared condition must be supplied. Umpire treats a
// missing input as an error, never as a default. A silently defaulted condition
// would offer a tool the profile should not have.
func parseAvailability(flags []string, declared map[string]string) (map[string]any, error) {
	if len(declared) == 0 {
		if len(flags) > 0 {
			return nil, fmt.Errorf("registry declares no availability conditions, got -availability %s", strings.Join(flags, " "))
		}
		return nil, nil
	}
	inputs := make(map[string]any, len(declared))
	for _, flagValue := range flags {
		name, value, ok := strings.Cut(flagValue, "=")
		if !ok {
			return nil, fmt.Errorf("-availability %q: want name=value", flagValue)
		}
		typ, known := declared[name]
		if !known {
			return nil, fmt.Errorf("-availability %q: no such condition; declared: %s", name, declaredConditions(declared))
		}
		typed, err := parseConditionValue(typ, value)
		if err != nil {
			return nil, fmt.Errorf("-availability %s: %w", name, err)
		}
		inputs[name] = typed
	}
	var missing []string
	for name := range declared {
		if _, ok := inputs[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("missing availability inputs: %s; declared: %s", strings.Join(missing, ", "), declaredConditions(declared))
	}
	return inputs, nil
}

// parseConditionValue converts one flag value to the JSON value Umpire reads
// for a condition of the declared type. Array members are comma-separated.
func parseConditionValue(typ, value string) (any, error) {
	switch typ {
	case "boolean":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return nil, fmt.Errorf("%q is not a boolean", value)
		}
		return b, nil
	case "number":
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a number", value)
		}
		return n, nil
	case "string":
		return value, nil
	case "string[]":
		return splitArray(value, func(item string) (any, error) { return item, nil })
	case "number[]":
		return splitArray(value, func(item string) (any, error) {
			n, err := strconv.ParseFloat(item, 64)
			if err != nil {
				return nil, fmt.Errorf("%q is not a number", item)
			}
			return n, nil
		})
	default:
		return nil, fmt.Errorf("declared type %q is not a condition type", typ)
	}
}

func splitArray(value string, parse func(string) (any, error)) (any, error) {
	if value == "" {
		return []any{}, nil
	}
	items := strings.Split(value, ",")
	out := make([]any, len(items))
	for i, item := range items {
		typed, err := parse(strings.TrimSpace(item))
		if err != nil {
			return nil, err
		}
		out[i] = typed
	}
	return out, nil
}

func declaredConditions(declared map[string]string) string {
	names := make([]string, 0, len(declared))
	for name, typ := range declared {
		names = append(names, name+"="+typ)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// store holds the current immutable registry and rebinds the MCP tool set when
// the underlying manifests change.
type store struct {
	mu      sync.Mutex
	sources []cliregistry.Source
	inputs  map[string]any
	// declared is the condition set the inputs were typed against. A reload
	// that declares a different one cannot be honoured without new flags.
	declared     map[string]string
	reg          *cliregistry.Registry
	availability map[string]cliregistry.ToolAvailability
	// applied is the tool set last registered on the server, so a rebind
	// removes exactly what it added.
	applied     []string
	fingerprint string
	// logState is what stderr last said about withheld entries, so a reason
	// edit is printed even though it changes nothing a client is offered.
	logState string
}

func newStore(paths []string, inputs map[string]any, declared map[string]string) *store {
	sources := make([]cliregistry.Source, len(paths))
	for i, p := range paths {
		sources[i] = cliregistry.Source{Path: p}
	}
	return newStoreSources(sources, inputs, declared)
}

func newStoreSources(sources []cliregistry.Source, inputs map[string]any, declared map[string]string) *store {
	return &store{sources: sources, inputs: inputs, declared: declared}
}

func (s *store) current() (*cliregistry.Registry, map[string]cliregistry.ToolAvailability) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reg, s.availability
}

// reload loads the manifests and adopts them.
func (s *store) reload() (bool, error) {
	reg, err := cliregistry.LoadSources(s.sources...)
	if err != nil {
		return false, err
	}
	return s.adopt(reg)
}

// adopt evaluates availability for reg and installs it. It reports whether the
// offered tool set changed, so an unchanged registry does not churn the tool
// list and its list_changed notification.
//
// A registry that now declares conditions other than the ones the inputs were
// typed against is refused: evaluating them would compare values the operator
// never supplied. A registry that drops its conditions reads no inputs at all,
// so it adopts cleanly.
func (s *store) adopt(reg *cliregistry.Registry) (bool, error) {
	declared := reg.AvailabilityInputs()
	inputs := s.inputs
	if len(declared) == 0 {
		inputs = nil
	} else if !maps.Equal(declared, s.declared) {
		return false, fmt.Errorf("the registry's availability conditions changed (now %s); restart with matching -availability flags",
			declaredConditions(declared))
	}
	availability, err := reg.Availability(inputs)
	if err != nil {
		return false, fmt.Errorf("availability: %w", err)
	}
	first := s.reg == nil
	fp := fingerprint(reg, availability)
	logged := logState(availability)
	changed := first || fp != s.fingerprint
	report := first || logged != s.logState
	s.mu.Lock()
	s.reg = reg
	s.availability = availability
	s.fingerprint = fp
	s.logState = logged
	s.mu.Unlock()
	if report {
		logUnavailable(availability)
	}
	return changed, nil
}

// logState covers what stderr says about withheld entries. It is kept apart
// from the fingerprint because a reason-only edit changes what an operator
// reads without changing what a model is offered.
func logState(availability map[string]cliregistry.ToolAvailability) string {
	var b strings.Builder
	for _, name := range unavailableNames(availability) {
		fmt.Fprintf(&b, "%s\u0000%s\u0000", name, availability[name].Reason)
	}
	return b.String()
}

// fingerprint covers what a client can see: the offered tools and their
// descriptors. An unavailable entry is absent from the hash, so a change that
// only takes a tool away still reads as a change.
func fingerprint(reg *cliregistry.Registry, availability map[string]cliregistry.ToolAvailability) string {
	tools := reg.Tools()
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	var b strings.Builder
	for _, t := range tools {
		if !availability[t.Name].Available {
			continue
		}
		schema, _ := json.Marshal(t.InputSchema)
		fmt.Fprintf(&b, "%s\u0000%s\u0000%s\u0000", t.Name, t.Description, schema)
	}
	return b.String()
}

// logUnavailable reports gated entries on stderr. tools/list has nowhere to
// carry a reason, so this is where an operator learns why a tool is missing.
func logUnavailable(availability map[string]cliregistry.ToolAvailability) {
	for _, name := range unavailableNames(availability) {
		fmt.Fprintf(os.Stderr, "cli-registry-mcp: %s is unavailable: %s\n", name, availability[name].Reason)
	}
}

func unavailableNames(availability map[string]cliregistry.ToolAvailability) []string {
	var names []string
	for name, a := range availability {
		if !a.Available {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// apply replaces the server's tool set with the currently offered tools,
// notifying list_changed when there was a previous set.
func (s *store) apply(srv *mcp.Server) {
	reg, availability := s.current()
	if reg == nil {
		return
	}
	s.mu.Lock()
	previous := s.applied
	s.mu.Unlock()
	if len(previous) > 0 {
		srv.RemoveTools(previous...)
	}
	var applied []string
	for _, t := range reg.Tools() {
		if !availability[t.Name].Available {
			continue
		}
		srv.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}, s.handler())
		applied = append(applied, t.Name)
	}
	s.mu.Lock()
	s.applied = applied
	s.mu.Unlock()
}

func (s *store) handler() mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		name := req.Params.Name
		reg, availability := s.current()
		if reg == nil {
			return errResult(errors.New("registry not loaded")), nil
		}
		// A reload can take a tool away before the next rebind reaches the
		// server, so the gate is checked at call time too.
		if a, ok := availability[name]; ok && !a.Available {
			return errResult(fmt.Errorf("tool %q is unavailable: %s", name, a.Reason)), nil
		}
		tool, ok := reg.Lookup(name)
		if !ok {
			return errResult(fmt.Errorf("unknown tool %q", name)), nil
		}
		var args map[string]any
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return errResult(fmt.Errorf("decode arguments: %w", err)), nil
			}
		}
		res, err := reg.Call(ctx, tool, args)
		if err != nil {
			return errResult(err), nil
		}
		return okResult(res), nil
	}
}

func okResult(res *cliregistry.Result) *mcp.CallToolResult {
	sc := map[string]any{
		"exit_code": res.ExitCode,
		"duration":  res.Duration.String(),
		"truncated": res.Truncated,
	}
	body := string(res.Stdout)
	if res.Decoded != nil {
		sc["decoded"] = res.Decoded
	} else {
		sc["stdout"] = body
	}
	return &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: body}},
		StructuredContent: sc,
	}
}

func errResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
		IsError: true,
	}
}

func (s *store) watch(srv *mcp.Server) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	// A manifest edited into an invalid state keeps the last good tool set
	// serving, and the same refusal would otherwise print every tick.
	var lastRefusal string
	for range t.C {
		changed, err := s.reload()
		if err != nil {
			if refusal := err.Error(); refusal != lastRefusal {
				fmt.Fprintln(os.Stderr, "cli-registry-mcp: reload:", err)
				lastRefusal = refusal
			}
			continue
		}
		lastRefusal = ""
		if changed {
			s.apply(srv)
		}
	}
}

const maxRequestBody = 1 << 20 // 1 MiB

func limitRequestBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		next.ServeHTTP(w, r)
	})
}

// authHandler enforces Host/Origin checks and optional bearer auth. Modeled on
// avenor's internal/mcpserver.
func authHandler(next http.Handler, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowedHost(r.Host) || !allowedOrigin(r.Header.Get("Origin")) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if token != "" && !bearerMatches(r.Header.Get("Authorization"), token) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func allowedHost(host string) bool {
	// A Host header carries an IPv6 literal in brackets, with or without a
	// port; a single colon is a port.
	h := strings.ToLower(host)
	if strings.HasPrefix(h, "[") {
		if end := strings.Index(h, "]"); end >= 0 {
			h = h[1:end]
		}
	} else if strings.Count(h, ":") == 1 {
		h = h[:strings.LastIndex(h, ":")]
	}
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func allowedOrigin(origin string) bool {
	if origin == "" {
		return true // non-browser clients send no Origin
	}
	return allowedHost(originHost(origin))
}

func originHost(origin string) string {
	o := strings.ToLower(origin)
	if i := strings.Index(o, "://"); i >= 0 {
		o = o[i+3:]
	}
	if i := strings.LastIndex(o, ":"); i >= 0 && !strings.Contains(o[i:], "]") {
		o = o[:i]
	}
	return o
}

func bearerMatches(header, want string) bool {
	const prefix = "Bearer "
	if !strings.HasPrefix(strings.ToLower(header), strings.ToLower(prefix)) {
		return false
	}
	got := strings.TrimSpace(header[len(prefix):])
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
