package cliregistry

import "fmt"

// Background is a tool's declared relationship to background execution: a job
// that outlives the call. A host that runs jobs reads it; any other host
// ignores it.
//
// The library declares the mode and enforces nothing. It starts no job, and a
// call through this package always runs to completion. The mode travels to the
// host on Tool.Background, and the host decides what a job is.
type Background string

const (
	// BackgroundNever means every call runs synchronously, to completion.
	BackgroundNever Background = "never"
	// BackgroundAllowed means a call runs as a job when the caller asks for
	// one. A tool that declares no mode is allowed. A registered command is a
	// real process, and a slow one is the caller's to wait for or to detach.
	BackgroundAllowed Background = "allowed"
	// BackgroundAlways means every call runs as a job. It suits a command that
	// returns as soon as it hands work to something else. A synchronous call
	// reports a start and leaves the caller no way to learn the end.
	BackgroundAlways Background = "always"
)

// parseBackground compiles a tool's declared background mode. An absent field,
// or an empty string, is BackgroundAllowed, the way an empty timeout takes its
// default. Any value the spec does not name fails the load, a misspelling
// included: no typo slides through as a default.
func parseBackground(value string) (Background, error) {
	switch Background(value) {
	case "":
		return BackgroundAllowed, nil
	case BackgroundNever, BackgroundAllowed, BackgroundAlways:
		return Background(value), nil
	}
	return "", fmt.Errorf("invalid background %q: must be %q, %q or %q",
		value, BackgroundNever, BackgroundAllowed, BackgroundAlways)
}
