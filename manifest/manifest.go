// Package manifest loads cli-registry manifests.
//
// JSON, YAML (.yaml/.yml), and TOML (.toml) are supported, detected by file
// extension (unknown extensions default to JSON). Non-JSON formats normalize
// to a JSON intermediate before a strict decode, so DisallowUnknownFields and
// null normalization apply uniformly across all formats — one JSON-land diff
// choke point.
//
// Stage 1 scope: format detection, normalization, decoding with unknown-field
// rejection, version validation, registry discovery (file | dir | repeated
// paths, deterministic order), duplicate tool-name detection (within a file
// and across files), all-or-nothing load semantics, and null normalization.
// LoadSources accepts on-disk paths and in-memory/stream manifests in one
// merge pass; Load is its paths-only shorthand.
// Schema/argv compilation happens in later stages against Document.Tools.
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	gotoml "github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
)

// SupportedManifestVersion is the accepted top-level manifest version.
const SupportedManifestVersion = 1

// Errors surfaced by the loader. Callers may wrap them for path context.
var (
	ErrUnsupportedVersion    = errors.New("unsupported manifest version")
	ErrDuplicateTool         = errors.New("duplicate tool name")
	ErrDuplicateAvailability = errors.New("duplicate availability declaration")
)

// Format identifies the encoding of a manifest file.
type Format int

const (
	// FormatJSON is the default and requires no external dependencies.
	FormatJSON Format = iota
	// FormatYAML covers .yaml and .yml extensions.
	FormatYAML
	// FormatTOML covers .toml extensions.
	FormatTOML
)

// FormatAuto is the zero value of Format, shared with FormatJSON. A Source
// that leaves Format unset reads its Data/Reader as the format DetectFormat
// infers from Name, so an unknown extension reads as JSON. Because it is the
// same value as FormatJSON, a Data/Reader source whose Name ends in .yaml,
// .yml, or .toml cannot be forced to JSON; pick a JSON name instead.
const FormatAuto = FormatJSON

// DetectFormat infers the manifest format from the file extension. Unknown
// extensions default to JSON so explicitly-passed paths without an extension
// continue to work.
func DetectFormat(path string) Format {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return FormatYAML
	case ".toml":
		return FormatTOML
	default:
		return FormatJSON
	}
}

// manifestExtensions are the recognized manifest extensions used when scanning
// a directory for manifests.
var manifestExtensions = map[string]bool{
	".json": true, ".yaml": true, ".yml": true, ".toml": true,
}

// Source is one manifest input to LoadSources: either an on-disk path or an
// in-memory/stream manifest. Exactly one of Path, Data, or Reader must be set.
type Source struct {
	// Path names a manifest file or directory on disk, using the same
	// discovery rules as Load. Mutually exclusive with Data and Reader.
	Path string
	// Name labels an in-memory or stream manifest in errors and
	// Document.ToolSource (for example "command: avenor manifest cli-registry"
	// or "<stdin>"). Required when Data or Reader is set; ignored for Path.
	Name string
	// Data holds raw manifest bytes. Mutually exclusive with Path and Reader.
	Data []byte
	// Reader streams raw manifest bytes. Mutually exclusive with Path and Data.
	Reader io.Reader
	// Format selects the encoding for Data and Reader. The zero value
	// (FormatAuto) detects it from Name with DetectFormat, so an unknown
	// extension reads as JSON; set FormatYAML or FormatTOML to override the
	// name. Ignored for Path, which always detects from the file extension.
	Format Format
}

// label names a source in configuration errors.
func (s Source) label() string {
	switch {
	case s.Path != "":
		return s.Path
	case s.Name != "":
		return s.Name
	default:
		return "unnamed"
	}
}

// validate rejects a Source that does not name exactly one input. index is
// zero-based and only shapes the message.
func (s Source) validate(index int) error {
	set := 0
	if s.Path != "" {
		set++
	}
	if s.Data != nil {
		set++
	}
	if s.Reader != nil {
		set++
	}
	if set == 0 {
		return fmt.Errorf("manifest source #%d: set exactly one of Path, Data or Reader", index+1)
	}
	if set > 1 {
		return fmt.Errorf("manifest source #%d (%s): set only one of Path, Data or Reader", index+1, s.label())
	}
	if s.Path == "" {
		if s.Name == "" {
			return fmt.Errorf("manifest source #%d: an in-memory or stream source requires Name", index+1)
		}
		if s.Format != FormatJSON && s.Format != FormatYAML && s.Format != FormatTOML {
			return fmt.Errorf("manifest source #%d (%s): unknown format %d", index+1, s.Name, s.Format)
		}
	}
	return nil
}

// Document is a decoded, null-normalized manifest ready for schema/argv
// compilation in later stages. Tool bodies are preserved as raw JSON so later
// stages control their own decoding.
type Document struct {
	// Path is the file the document was parsed from.
	Path string
	// Version is the validated top-level manifest version.
	Version int
	// Tools maps tool name to its raw (null-normalized) body.
	Tools map[string]json.RawMessage
	// ToolSource records the file path or source Name each tool came from,
	// for dedup errors and later error context.
	ToolSource map[string]string
	// ToolSourceDir records the manifest file's directory for each
	// file-backed tool. Tools loaded from in-memory or stream sources have
	// no entry here because they have no directory on disk.
	ToolSourceDir map[string]string
	// Availability is the raw (null-normalized) registry-level availability
	// block, or nil when the manifest declares none. Compiled against the
	// tool set at registry build time.
	Availability json.RawMessage
}

// envelope is the typed top-level manifest shape used for unknown-field
// rejection at the document level.
type envelope struct {
	Version      int                        `json:"version"`
	Tools        map[string]json.RawMessage `json:"tools"`
	Availability json.RawMessage            `json:"availability"`
}

// Parse reads and validates a single manifest file into a Document.
func Parse(path string) (*Document, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("manifest %s: %w", path, err)
	}
	return parse(path, data)
}

// Decode normalizes raw manifest bytes by path's extension and decodes them
// into dst (any Go struct) with unknown fields rejected. Useful for callers
// that have already read the bytes or preprocessed them.
func Decode(path string, data []byte, dst any) error {
	return decode(path, DetectFormat(path), data, dst)
}

// decode is Decode with an explicit format, for sources whose encoding does
// not come from a file extension. name labels the source in errors.
func decode(name string, format Format, data []byte, dst any) error {
	jsonBytes, err := normalizeToJSON(name, format, data)
	if err != nil {
		return err
	}
	// Duplicate-key detection must run on the raw normalized bytes BEFORE
	// stripNull: stripping round-trips through a Go map, which would already
	// have collapsed duplicate keys by the time it ran.
	if err := detectDuplicateKeys(jsonBytes); err != nil {
		return fmt.Errorf("normalize %s: %w", name, err)
	}
	jsonBytes, err = stripNull(jsonBytes)
	if err != nil {
		return fmt.Errorf("normalize %s: %w", name, err)
	}
	dec := json.NewDecoder(bytes.NewReader(jsonBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("decode %s: %w", name, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("decode %s: multiple top-level values", name)
		}
		return fmt.Errorf("decode %s: trailing data: %w", name, err)
	}
	return nil
}

func parse(path string, data []byte) (*Document, error) {
	return parseSource(path, filepath.Dir(path), DetectFormat(path), data)
}

// parseSource decodes one manifest body under name, using format for
// normalization. name is recorded on the Document and every tool it holds;
// dir is recorded in ToolSourceDir when non-empty (file-backed sources).
func parseSource(name, dir string, format Format, data []byte) (*Document, error) {
	var env envelope
	if err := decode(name, format, data, &env); err != nil {
		return nil, err
	}
	if env.Version != SupportedManifestVersion {
		return nil, fmt.Errorf("manifest %s: version %d: %w", name, env.Version, ErrUnsupportedVersion)
	}
	if env.Tools == nil {
		env.Tools = map[string]json.RawMessage{}
	}
	doc := &Document{
		Path:          name,
		Version:       env.Version,
		Tools:         env.Tools,
		ToolSource:    map[string]string{},
		ToolSourceDir: map[string]string{},
		Availability:  env.Availability,
	}
	for tool := range env.Tools {
		doc.ToolSource[tool] = name
		if dir != "" {
			doc.ToolSourceDir[tool] = dir
		}
	}
	return doc, nil
}

// Load reads every manifest reachable from paths and merges them into one
// Document. A path may be a file, a directory (all manifests within, in
// deterministic order), or repeated paths; each becomes a Path Source for
// LoadSources.
func Load(paths ...string) (*Document, error) {
	sources := make([]Source, len(paths))
	for i, p := range paths {
		sources[i] = Source{Path: p}
	}
	return LoadSources(sources...)
}

// LoadSources reads and merges the given sources into one Document. Path
// sources expand exactly like Load; Data and Reader sources join the same
// merge pass, so duplicate tool names, duplicate availability blocks, and
// version conflicts fail identically across disk and in-memory input. Errors
// and Document.ToolSource name the source's Path or Name, so a caller gets
// attribution without rewriting paths. LoadSources is all-or-nothing.
func LoadSources(sources ...Source) (*Document, error) {
	st := mergeState{}
	merged := &Document{
		Path:          "merged",
		Tools:         map[string]json.RawMessage{},
		ToolSource:    map[string]string{},
		ToolSourceDir: map[string]string{},
	}
	seen := map[string]bool{}
	for i, src := range sources {
		if err := src.validate(i); err != nil {
			return nil, err
		}
		if src.Path != "" {
			files, err := discover(seen, src.Path)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				doc, err := Parse(f)
				if err != nil {
					return nil, err
				}
				if err := mergeDoc(merged, doc, &st); err != nil {
					return nil, err
				}
			}
			continue
		}
		data := src.Data
		if src.Reader != nil {
			b, err := io.ReadAll(src.Reader)
			if err != nil {
				return nil, fmt.Errorf("manifest %s: read: %w", src.Name, err)
			}
			data = b
		}
		format := src.Format
		if format == FormatAuto {
			format = DetectFormat(src.Name)
		}
		doc, err := parseSource(src.Name, "", format, data)
		if err != nil {
			return nil, err
		}
		if err := mergeDoc(merged, doc, &st); err != nil {
			return nil, err
		}
	}
	return merged, nil
}

// mergeState carries the cross-source invariants through one merge pass.
type mergeState struct {
	version          int
	availabilityFrom string
}

// mergeDoc folds one parsed document into merged, reporting duplicate tools,
// duplicate availability blocks, and version conflicts against the sources
// seen so far. Messages name doc.Path, which is the file path or Source.Name.
func mergeDoc(merged *Document, doc *Document, st *mergeState) error {
	if st.version == 0 {
		st.version = doc.Version
	} else if doc.Version != st.version {
		return fmt.Errorf("manifest %s: version %d conflicts with %d: %w", doc.Path, doc.Version, st.version, ErrUnsupportedVersion)
	}
	merged.Version = st.version
	if doc.Availability != nil {
		if merged.Availability != nil {
			return fmt.Errorf("manifest %s: availability already declared in %s: %w", doc.Path, st.availabilityFrom, ErrDuplicateAvailability)
		}
		merged.Availability = doc.Availability
		st.availabilityFrom = doc.Path
	}
	for name, body := range doc.Tools {
		if _, dup := merged.Tools[name]; dup {
			return fmt.Errorf("tool %q defined in both %s and %s: %w", name, merged.ToolSource[name], doc.ToolSource[name], ErrDuplicateTool)
		}
		merged.Tools[name] = body
		merged.ToolSource[name] = doc.ToolSource[name]
		if dir, ok := doc.ToolSourceDir[name]; ok {
			merged.ToolSourceDir[name] = dir
		}
	}
	return nil
}

// Discover returns the deterministic, sorted, de-duplicated list of manifest
// files across the given paths. Directory paths are scanned for recognized
// manifest extensions (.json/.yaml/.yml/.toml).
func Discover(paths ...string) ([]string, error) {
	files, err := discover(map[string]bool{}, paths...)
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// discover expands paths like Discover without the final sort. seen is
// shared across calls so a file reachable from more than one Path source is
// loaded once, at its first position.
func discover(seen map[string]bool, paths ...string) ([]string, error) {
	var files []string
	var add func(f string) error
	add = func(f string) error {
		abs, err := filepath.Abs(f)
		if err != nil {
			return err
		}
		if seen[abs] {
			return nil
		}
		seen[abs] = true
		files = append(files, abs)
		return nil
	}
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("discover %s: %w", p, err)
		}
		if !info.IsDir() {
			if err := add(p); err != nil {
				return nil, err
			}
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, fmt.Errorf("discover dir %s: %w", p, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if !manifestExtensions[strings.ToLower(filepath.Ext(e.Name()))] {
				continue
			}
			if err := add(filepath.Join(p, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	sort.Strings(files)
	return files, nil
}

// stripNull removes null-valued object members recursively. It operates on the
// whole document: for CLI registration, null and absent are equivalent, so a
// null member is discarded everywhere. null array elements are preserved (and
// remain invalid at validation time).
func stripNull(b []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	stripped := stripNullValue(v)
	out, err := json.Marshal(stripped)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func stripNullValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if val == nil {
				continue
			}
			out[k] = stripNullValue(val)
		}
		return out
	case []any:
		for i := range t {
			t[i] = stripNullValue(t[i])
		}
		return t
	default:
		return v
	}
}

// detectDuplicateKeys rejects any JSON object with a repeated key. Go's JSON
// decoder collapses duplicate object keys (last wins), so this check runs on
// the normalized bytes before typed decoding — required to catch duplicate
// tool names within a single file.
func detectDuplicateKeys(b []byte) error {
	type cont struct {
		isObj   bool
		keys    map[string]bool
		needKey bool
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	stack := []cont{{isObj: true, keys: map[string]bool{}, needKey: true}} // implicit root
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				// the container fills the parent's value slot
				if n := len(stack); n > 0 {
					stack[n-1].needKey = true
				}
				stack = append(stack, cont{isObj: true, keys: map[string]bool{}, needKey: true})
			case '[':
				if n := len(stack); n > 0 {
					stack[n-1].needKey = true
				}
				stack = append(stack, cont{isObj: false})
			case '}', ']':
				stack = stack[:len(stack)-1]
			}
		case string:
			top := &stack[len(stack)-1]
			if top.isObj && top.needKey {
				if top.keys[v] {
					return fmt.Errorf("duplicate object key %q", v)
				}
				top.keys[v] = true
				top.needKey = false
			} else if top.isObj {
				top.needKey = true
			}
		default:
			if top := &stack[len(stack)-1]; top.isObj {
				top.needKey = true
			}
		}
	}
	return nil
}

// normalizeToJSON converts non-JSON manifest data into a JSON byte slice
// suitable for the strict json.Decoder path, using format when it names one.
// JSON data is returned as-is so error offsets stay accurate.
func normalizeToJSON(name string, format Format, data []byte) ([]byte, error) {
	switch format {
	case FormatYAML:
		return yamlToJSON(name, data)
	case FormatTOML:
		return tomlToJSON(name, data)
	default:
		return data, nil
	}
}

func yamlToJSON(path string, data []byte) ([]byte, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var node any
	if err := dec.Decode(&node); err != nil {
		if err == io.EOF {
			return nil, fmt.Errorf("manifest %s: empty YAML document", path)
		}
		return nil, fmt.Errorf("manifest %s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err != nil {
			return nil, fmt.Errorf("manifest %s: %w", path, err)
		}
		return nil, fmt.Errorf("manifest %s: multiple YAML documents", path)
	}
	out, err := json.Marshal(node)
	if err != nil {
		return nil, fmt.Errorf("normalize YAML %s: %w", path, err)
	}
	return out, nil
}

func tomlToJSON(path string, data []byte) ([]byte, error) {
	var node any
	if err := gotoml.Unmarshal(data, &node); err != nil {
		return nil, fmt.Errorf("manifest %s: %w", path, err)
	}
	out, err := json.Marshal(node)
	if err != nil {
		return nil, fmt.Errorf("normalize TOML %s: %w", path, err)
	}
	return out, nil
}
