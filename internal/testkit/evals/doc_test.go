package evals

import "testing"

// TestRegisterProgram checks that a registered helper program can be looked up
// and run.
func TestRegisterProgram(t *testing.T) {
	const name = "evals-test-helper"
	want := 7
	registerProgram(name, func() int { return want })
	t.Cleanup(func() { delete(helperPrograms, name) })
	run, ok := helperPrograms[name]
	if !ok {
		t.Fatalf("registerProgram did not register %q", name)
	}
	if got := run(); got != want {
		t.Fatalf("registered run returned %d, want %d", got, want)
	}
}

// TestRegisterProgramRejectsInvalid checks that an empty helper name or a nil
// run function panics.
func TestRegisterProgramRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		run  func() int
	}{
		{name: "", run: func() int { return 0 }},
		{name: "evals-test-invalid", run: nil},
	}
	for _, tc := range cases {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("registerProgram(%q, %v) did not panic", tc.name, tc.run != nil)
				}
			}()
			registerProgram(tc.name, tc.run)
		}()
	}
}

// TestRegisterProgramRejectsDuplicate checks that registering the same helper
// name twice panics.
func TestRegisterProgramRejectsDuplicate(t *testing.T) {
	const name = "evals-test-duplicate"
	registerProgram(name, func() int { return 0 })
	t.Cleanup(func() { delete(helperPrograms, name) })
	defer func() {
		if recover() == nil {
			t.Fatalf("duplicate registerProgram(%q) did not panic", name)
		}
	}()
	registerProgram(name, func() int { return 1 })
}
