package cliregistry

// This file implements the registry surface: loading, enumeration, calling,
// options, and typed errors. The public contract (types, invariants,
// thread-safety) is documented in doc.go and specs/*.md.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/sdougbrown/cli-registry/manifest"
	"github.com/sdougbrown/cli-registry/schema"
)

// StructuralIssue is re-exported from the schema package as the public issue
// type (doc.go contract).
type StructuralIssue = schema.StructuralIssue

// Source is re-exported from the manifest package as the public loader input
// type: an on-disk Path, or an in-memory/stream manifest carried in Data or
// Reader and labelled by Name.
type Source = manifest.Source

// Format is re-exported from the manifest package so callers can name a
// Source's encoding without importing manifest directly.
type Format = manifest.Format

// Manifest encodings accepted by a Source. FormatAuto is the zero value and
// detects the format from Source.Name.
const (
	FormatAuto = manifest.FormatAuto
	FormatJSON = manifest.FormatJSON
	FormatYAML = manifest.FormatYAML
	FormatTOML = manifest.FormatTOML
)

// LoadError indicates the registry could not be loaded (discovery, decode,
// version, or duplicate-tool problems in the manifests).
type LoadError struct {
	Err error
}

func (e *LoadError) Error() string {
	if e.Err == nil {
		return "registry load failed"
	}
	return "registry load failed: " + e.Err.Error()
}
func (e *LoadError) Unwrap() error { return e.Err }

// DefinitionError indicates a tool body failed to compile — unsupported schema
// vocabulary, bad argv bindings, or an unresolvable command path.
type DefinitionError struct {
	Tool string
	// Source is the manifest file the tool was defined in, when the loader
	// knows it, so a failure in a multi-file load names where to fix it.
	Source string
	Err    error
}

func (e *DefinitionError) Error() string {
	if e.Source == "" {
		return fmt.Sprintf("tool %q definition: %v", e.Tool, e.Err)
	}
	return fmt.Sprintf("tool %q definition in %s: %v", e.Tool, e.Source, e.Err)
}
func (e *DefinitionError) Unwrap() error { return e.Err }

// ValidationError indicates the call args were refused before anything was
// built. The args failed the tool's input schema, or a declared input rule
// rejects them. The same refusal applies to a value a binding would emit as
// a separate argv element, which the command would read as an option. No
// process was spawned.
type ValidationError struct {
	Tool   string
	Issues []StructuralIssue
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("tool %q validation failed (%d issue(s))", e.Tool, len(e.Issues))
}

// ExecError indicates the process ran to completion but exited outside the
// tool's success exit codes. It carries what the process wrote before it
// exited, so a host can show the output that came with the failure.
type ExecError struct {
	Tool      string
	Args      []string
	ExitCode  int
	Stdout    []byte
	Stderr    []byte
	Truncated bool
}

func (e *ExecError) Error() string {
	return fmt.Sprintf("tool %q exited %d: %s", e.Tool, e.ExitCode, string(e.Stderr))
}

// TimeoutError indicates the process was stopped before it finished and
// carries the partial output captured before the stop. It is returned in two
// cases:
//
//   - the plan's own timeout elapsed (Cause is nil);
//   - the caller's context ended the run (Cause is ctx.Err(), either
//     context.Canceled or context.DeadlineExceeded).
//
// A context-terminated run keeps this type because v0.1.0 reported it that
// way: an existing timeout branch keeps catching it, and IsCanceled (or
// errors.Is with the context error, through Unwrap) tells the two cases apart.
type TimeoutError struct {
	Tool string
	Args []string
	// Timeout is how long the process was allowed to run.
	Timeout time.Duration
	// Timout is a deprecated alias for Timeout, kept so callers that read or
	// set the misspelled field keep working. Both are set.
	Timout time.Duration
	// Cause is the context error that stopped the run, and nil when the
	// timeout did. Unwrap returns it.
	Cause     error
	Stdout    []byte
	Stderr    []byte
	Truncated bool
}

func (e *TimeoutError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("tool %q stopped: %v", e.Tool, e.Cause)
	}
	d := e.Timeout
	if d == 0 {
		d = e.Timout
	}
	return fmt.Sprintf("tool %q timed out after %s", e.Tool, d)
}

// Unwrap returns the context error that stopped the run, so
// errors.Is(err, context.Canceled) and errors.Is(err, context.DeadlineExceeded)
// report the caller's own cause.
func (e *TimeoutError) Unwrap() error { return e.Cause }

// Registry is a compiled, immutable, thread-safe set of tools.
type Registry struct {
	tools map[string]*tool
	order []string // deterministic tool name order
	// availability is the compiled registry-level availability block, or nil
	// when the manifest declares none.
	availability *availability
}

// Load reads every manifest reachable from paths and compiles the registry.
// Every tool must compile; a single bad tool fails the whole load
// (all-or-nothing). Load is shorthand for LoadSources with one Path source
// per path.
func Load(paths ...string) (*Registry, error) {
	sources := make([]Source, len(paths))
	for i, p := range paths {
		sources[i] = Source{Path: p}
	}
	return LoadSources(sources...)
}

// LoadSources reads every manifest reachable from sources and compiles the
// registry, exactly as Load does for paths. A Source may name an on-disk path
// or carry an in-memory/stream manifest, so a caller can merge a manifest it
// produced (with Source.Name as the attribution) with manifests on disk. The
// same merge, duplicate, and version rules apply across both kinds. Every tool
// must compile; a single bad tool fails the whole load.
func LoadSources(sources ...Source) (*Registry, error) {
	doc, err := manifest.LoadSources(sources...)
	if err != nil {
		return nil, &LoadError{Err: err}
	}
	return compileDocument(doc)
}

func compileDocument(doc *manifest.Document) (*Registry, error) {
	r := &Registry{tools: map[string]*tool{}}
	for name := range doc.Tools {
		if err := r.compileTool(doc, name); err != nil {
			return nil, &DefinitionError{Tool: name, Source: doc.ToolSource[name], Err: err}
		}
	}
	for name := range r.tools {
		r.order = append(r.order, name)
	}
	sort.Strings(r.order)
	if doc.Availability != nil {
		avail, err := compileAvailability(doc.Availability, r.order)
		if err != nil {
			return nil, &LoadError{Err: fmt.Errorf("availability block: %w", err)}
		}
		r.availability = avail
	}
	return r, nil
}

// Tools returns the compiled tools in deterministic (name-sorted) order.
func (r *Registry) Tools() []Tool {
	out := make([]Tool, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.tools[name].descriptor())
	}
	return out
}

// Lookup returns the compiled Tool for name, or (zero, false).
func (r *Registry) Lookup(name string) (Tool, bool) {
	t, ok := r.tools[name]
	if !ok {
		return Tool{}, false
	}
	return t.descriptor(), true
}

// EnvBindings returns the env bindings the named tool's manifest declares,
// in name order, or false when no tool answers to the name. The bindings
// are the ones Plan resolves, so a host that validates references at load
// asks the same question the resolution does.
func (r *Registry) EnvBindings(tool string) ([]EnvBinding, bool) {
	t, ok := r.tools[tool]
	if !ok {
		return nil, false
	}
	names := make([]string, 0, len(t.env))
	for name := range t.env {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]EnvBinding, 0, len(names))
	for _, name := range names {
		out = append(out, ParseEnvBinding(name, t.env[name]))
	}
	return out, true
}

// Call validates args against tool's schema and input rules, builds argv,
// spawns the command, and returns the decoded result. Args that fail
// validation return a *ValidationError before any process is spawned.
//
// Call is Plan plus the library's own exec: a host that runs commands itself
// uses Plan and Finish instead, and sees the same classification.
func (r *Registry) Call(ctx context.Context, tool Tool, args map[string]any, opt ...Option) (*Result, error) {
	p, err := r.Plan(tool, args, opt...)
	if err != nil {
		return nil, err
	}
	return p.run(ctx)
}

// Result is the decoded outcome of a tool call.
type Result struct {
	Stdout    []byte
	Stderr    []byte
	Truncated bool
	ExitCode  int
	Decoded   any
	Duration  time.Duration
}

// Option configures a single call.
type Option func(*callOptions)

type callOptions struct {
	cwd     string // requested cwd ("" = manifest-scoped/inherit)
	timeout time.Duration
	env     map[string]string // extra, overriding declared defaults
	scoped  ScopedResolver    // resolves scoped references for Call; nil = refuse them
}

func defaultCallOptions() callOptions {
	return callOptions{env: map[string]string{}}
}

// WithCWD requests a working directory for the call. In "allow" cwd mode the
// requested path must fall within the tool's allowed roots, else the call
// fails. A tool without an allow scope leaves the working directory to the
// host, so a request for one is accepted as given. Either way Plan resolves it
// to an absolute path with symlinks resolved and reports it as Plan.Dir; a
// directory that cannot be fully resolved (missing, dangling symlink, loop or
// unreadable) is an error at plan time.
func WithCWD(dir string) Option { return func(o *callOptions) { o.cwd = dir } }

// WithTimeout overrides the tool's default timeout for a single call.
func WithTimeout(d time.Duration) Option { return func(o *callOptions) { o.timeout = d } }

// WithEnv adds or overrides declared environment variables for a single call.
func WithEnv(k, v string) Option { return func(o *callOptions) { o.env[k] = v } }

// WithScopedResolver gives Call the resolver for a manifest's scoped
// references (a `session:NAME` value). Without it, Call refuses a tool whose
// manifest declares one; a host that knows the scope passes its resolver and
// the reference resolves the way ResolveEnvScoped resolves it.
func WithScopedResolver(scoped ScopedResolver) Option {
	return func(o *callOptions) { o.scoped = scoped }
}

// IsTimeout reports whether err is a *TimeoutError (errors.As-aware helper). A
// context-terminated run is also a *TimeoutError, for v0.1.0 compatibility;
// use IsCanceled to tell it apart from the plan's own timeout.
func IsTimeout(err error) bool { var te *TimeoutError; return errors.As(err, &te) }

// IsCanceled reports whether err carries the end of the caller's context —
// context.Canceled or context.DeadlineExceeded — rather than the plan's own
// timeout. It follows the wrapped cause, so it works on any error that wraps a
// context error, not just on Call's own returns.
func IsCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
