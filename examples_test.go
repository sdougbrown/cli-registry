package cliregistry

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// exampleManifest resolves examples/fn.json relative to this test file so the
// tests run from any working directory.
func exampleManifest(t *testing.T) string {
	t.Helper()
	ensureOnPath(t, "python3")
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(thisFile), "examples", "fn.json")
}

func TestExampleFnRegistryLoads(t *testing.T) {
	r, err := Load(exampleManifest(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := r.Lookup("notes"); !ok {
		t.Fatal(`tool "notes" not found in examples/fn.json`)
	}
}

func TestExampleFnPlan(t *testing.T) {
	r, err := Load(exampleManifest(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	tool, _ := r.Lookup("notes")
	p, err := r.Plan(tool, map[string]any{"data": map[string]any{"op": "add", "title": "x", "body": "y"}})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if p.Stdin == nil {
		t.Fatal("Stdin is nil, want the json binding's marshaled input")
	}
	want := `{"body":"y","op":"add","title":"x"}`
	if *p.Stdin != want {
		t.Fatalf("Stdin = %q, want %q", *p.Stdin, want)
	}
	if !slices.Contains(p.Argv, "--data-stdin") {
		t.Fatalf("Argv = %v, want it to contain --data-stdin", p.Argv)
	}
}

// scratchdbManifest resolves examples/scratchdb.json relative to this test
// file so the tests run from any working directory.
func scratchdbManifest(t *testing.T) string {
	t.Helper()
	ensureOnPath(t, "sh")
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(thisFile), "examples", "scratchdb.json")
}

func TestExampleScratchdbLoads(t *testing.T) {
	r, err := Load(scratchdbManifest(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, name := range []string{"scratch_query", "scratch_exec"} {
		if _, ok := r.Lookup(name); !ok {
			t.Fatalf("tool %q not found in examples/scratchdb.json", name)
		}
	}
}

// TestExampleScratchdbPlan pins the manifest's env bindings and stdin
// binding: the sql property goes to stdin, POO_SCRATCH_DB forwards only when
// the host has it, and session:id resolves through the host's scoped resolver.
func TestExampleScratchdbPlan(t *testing.T) {
	r, err := Load(scratchdbManifest(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	tool, _ := r.Lookup("scratch_query")
	p, err := r.Plan(tool, map[string]any{"sql": "SELECT 1"})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if p.Stdin == nil || *p.Stdin != "SELECT 1" {
		t.Fatalf("Stdin = %v, want %q", p.Stdin, "SELECT 1")
	}
	if slices.Contains(p.Argv, "SELECT 1") {
		t.Fatalf("Argv = %v, want the sql on stdin, not in argv", p.Argv)
	}

	env, err := p.ResolveEnvScoped(
		func(string) (string, bool) { return "", false },
		func(scope, name string) (string, error) {
			if scope != "session" || name != "id" {
				return "", fmt.Errorf("unexpected scoped reference %s:%s", scope, name)
			}
			return "sess-1", nil
		},
	)
	if err != nil {
		t.Fatalf("ResolveEnvScoped: %v", err)
	}
	if !slices.Contains(env, "SCRATCH_SESSION_ID=sess-1") {
		t.Fatalf("env = %v, want SCRATCH_SESSION_ID=sess-1", env)
	}
	if slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "SCRATCH_DB=") }) {
		t.Fatalf("env = %v, want no SCRATCH_DB when the host has no POO_SCRATCH_DB", env)
	}

	env, err = p.ResolveEnvScoped(
		func(name string) (string, bool) {
			v, ok := map[string]string{"POO_SCRATCH_DB": "/tmp/shared.db"}[name]
			return v, ok
		},
		func(scope, name string) (string, error) { return "sess-1", nil },
	)
	if err != nil {
		t.Fatalf("ResolveEnvScoped with POO_SCRATCH_DB: %v", err)
	}
	if !slices.Contains(env, "SCRATCH_DB=/tmp/shared.db") {
		t.Fatalf("env = %v, want SCRATCH_DB=/tmp/shared.db", env)
	}

	// A scoped reference with no resolver fails: a host that cannot answer
	// session:id must not spawn the tool with an empty session id.
	_, err = p.ResolveEnv(func(string) (string, bool) { return "", false })
	if err == nil || !strings.Contains(err.Error(), "session:id") {
		t.Fatalf("ResolveEnv error = %v, want a session:id failure", err)
	}
}

func TestExampleFnPlanRejectsMissingOp(t *testing.T) {
	r, err := Load(exampleManifest(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	tool, _ := r.Lookup("notes")
	_, err = r.Plan(tool, map[string]any{"data": map[string]any{"title": "x"}})
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Plan error = %v (%T), want *ValidationError", err, err)
	}
}
