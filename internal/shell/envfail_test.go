package shell

import "testing"

// TestEnvironmentFailure: each environment cause is named, and a compile error or a failing test is the code's ("").
func TestEnvironmentFailure(t *testing.T) {
	cases := []struct {
		name string
		r    Result
		env  bool
	}{
		{"missing program", Result{Exit: 127, Output: `"cargo": executable file not found in $PATH`}, true},
		{"sandbox denial", Result{Exit: 1, Output: "open /Users/x/.cache/go-build/ab: operation not permitted"}, true},
		{"module download", Result{Exit: 1, Output: "go: example.com/m@v1.0.0: Get \"https://proxy.golang.org/...\": dial tcp: lookup proxy.golang.org: no such host"}, true},
		{"cap", Result{Exit: -1, Stopped: "the command ran past its timeout (2m0s) and was killed"}, true},
		{"compile error", Result{Exit: 1, Output: "./x.go:3:30: undefined: c"}, false},
		{"failing test", Result{Exit: 1, Output: "--- FAIL: TestAdd (0.00s)\nFAIL"}, false},
		{"passed", Result{Exit: 0}, false},
	}
	for _, c := range cases {
		if got := EnvironmentFailure(c.r); (got != "") != c.env {
			t.Errorf("%s: %q, want environment=%v", c.name, got, c.env)
		}
	}
}
