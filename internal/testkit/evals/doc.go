// Package evals runs devflow-workflow scenarios and judges whether sessions
// follow the skill. Scenarios run against the real devflow service and its
// built-in train module through the single devflow MCP server, with the fake
// GitHub server and sandbox repositories; golden records hold normalized
// observations of the end state.
package evals

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var helperPrograms = map[string]func() int{}

// registerProgram registers the helper program that a test binary plays when
// it is invoked under name. run returns the process exit code. Registering an
// empty name, a nil run or a name twice panics.
func registerProgram(name string, run func() int) {
	if name == "" || run == nil {
		panic("evals: invalid helper program registration")
	}
	if _, exists := helperPrograms[name]; exists {
		panic("evals: duplicate helper program " + name)
	}
	helperPrograms[name] = run
}

// Main runs the helper program registered for the executed file name, or runs
// the tests when the process has no registered helper name.
func Main(m *testing.M) {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	if run, ok := helperPrograms[name]; ok {
		os.Exit(run())
	}
	os.Exit(m.Run())
}
