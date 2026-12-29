package cliregistry

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ensureOnPath makes each command name resolvable by exec.LookPath for the
// duration of t without requiring Unix utilities or external tools on the host.
// Tests that call it only load or plan manifests; they do not execute the stub.
func ensureOnPath(t *testing.T, names ...string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return
	}
	dir := t.TempDir()
	for _, name := range missing {
		filename := name
		if runtime.GOOS == "windows" {
			filename += ".exe"
		}
		if err := os.WriteFile(filepath.Join(dir, filename), nil, 0o755); err != nil {
			t.Fatalf("create stub %s: %v", filename, err)
		}
	}
	path := dir
	if cur := os.Getenv("PATH"); cur != "" {
		path = dir + string(os.PathListSeparator) + cur
	}
	t.Setenv("PATH", path)
}

// waitForFile polls for path to appear. Fixtures use it to synchronise on
// something the child has already done, instead of sleeping and hoping.
// Portable on purpose: tests without a build tag need it too.
func waitForFile(t *testing.T, path string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

// waitForPID polls path until its contents parse as a process id and returns
// it. Fixtures write pid files with os.WriteFile, which truncates before it
// writes. Waiting only for the file to exist can observe it empty, which the
// caller would take for a parse error on a healthy run.
func waitForPID(t *testing.T, path string, d time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(b))); convErr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for a pid in %s", path)
	return 0
}
