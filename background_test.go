package cliregistry

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// backgroundRegistry loads a one-tool manifest. background is the declared
// value, or nil for no declaration; env is added to the fixture's environment.
// The tool runs the test binary's helper process, so a test that calls it gets
// a real child without depending on any installed command.
func backgroundRegistry(t *testing.T, background *string, env map[string]string) (*Registry, error) {
	t.Helper()
	toolEnv := map[string]string{"GO_WANT_HELPER_PROCESS": "1"}
	for k, v := range env {
		toolEnv[k] = v
	}
	body := map[string]any{
		"description": "d",
		"command":     []string{helperBin(t), "-test.run=TestHelperProcess", "--"},
		"env":         toolEnv,
		"timeout":     "5s",
		"inputSchema": map[string]any{
			"type": "object", "properties": map[string]any{}, "additionalProperties": false,
		},
		"bindings": []any{},
	}
	if background != nil {
		body["background"] = *background
	}
	doc := map[string]any{"version": 1, "tools": map[string]any{"job": body}}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tools.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

// declare returns a background value to declare, which an empty string
// distinguishes from no declaration at all.
func declare(value string) *string { return &value }

// A tool that declares no background mode may run as a job when the caller
// asks for one: a registered command is a real process, and the default says
// so. An empty declaration is no declaration, the way an empty timeout is.
func TestBackgroundDefaultsToAllowed(t *testing.T) {
	for _, declared := range []*string{nil, declare("")} {
		reg, err := backgroundRegistry(t, declared, nil)
		if err != nil {
			t.Fatalf("load with %v: %v", declared, err)
		}
		if got := mustTool(t, reg, "job").Background; got != BackgroundAllowed {
			t.Errorf("background with %v = %q, want %q", declared, got, BackgroundAllowed)
		}
	}
}

// A declared mode reaches the host on the descriptor, and both accessors
// report it: a host reads the same value whether it looks one tool up or lists
// them all.
func TestDeclaredBackgroundModeReachesTheDescriptor(t *testing.T) {
	for _, mode := range []Background{BackgroundNever, BackgroundAllowed, BackgroundAlways} {
		t.Run(string(mode), func(t *testing.T) {
			reg, err := backgroundRegistry(t, declare(string(mode)), nil)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			looked, ok := reg.Lookup("job")
			if !ok {
				t.Fatal(`Lookup("job") = false`)
			}
			if looked.Background != mode {
				t.Errorf("Lookup background = %q, want %q", looked.Background, mode)
			}
			tools := reg.Tools()
			if len(tools) != 1 {
				t.Fatalf("Tools() returned %d tools, want 1", len(tools))
			}
			if tools[0].Background != mode {
				t.Errorf("Tools background = %q, want %q", tools[0].Background, mode)
			}
		})
	}
}

// A value the spec does not name fails the load instead of settling on the
// default, so a misspelling cannot quietly grant or refuse background
// execution.
func TestUnnamedBackgroundModeFailsTheLoad(t *testing.T) {
	for _, declared := range []string{"sometimes", "Always", "allow"} {
		t.Run(declared, func(t *testing.T) {
			_, err := backgroundRegistry(t, declare(declared), nil)
			var de *DefinitionError
			if !errors.As(err, &de) {
				t.Fatalf("Load = %T (%v), want *DefinitionError", err, err)
			}
			msg := err.Error()
			if !strings.Contains(msg, `"job"`) || !strings.Contains(msg, "invalid background") {
				t.Fatalf("error %q does not name the tool and the field", msg)
			}
		})
	}
}

// The declaration changes nothing about the library's own execution: a call
// of a tool that always runs as a job still runs the command to completion and
// returns its result. The fixture prints only after its sleep, so the output
// can arrive only from a call that waited for the exit; only the host turns
// the mode into a job.
func TestAlwaysBackgroundCallRunsToCompletion(t *testing.T) {
	reg, err := backgroundRegistry(t, declare("always"), map[string]string{"FAKE_SLEEP": "100ms"})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	res, err := reg.Call(context.Background(), mustTool(t, reg, "job"), map[string]any{})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if got := string(res.Stdout); got != "hello\n" {
		t.Fatalf("stdout = %q, want the fixture's post-sleep output", got)
	}
	if res.Duration < 100*time.Millisecond {
		t.Fatalf("duration = %s, want at least the fixture's sleep", res.Duration)
	}
}
