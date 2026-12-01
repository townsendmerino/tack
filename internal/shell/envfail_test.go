package shell

import "testing"

// TestEnvironmentFailure: the environment is blamed only on evidence the code cannot produce: a missing program (exit
// 127) or the Go toolchain's own unindented "go: " line naming a sandbox refusal or a network fetch. The same words in a
// failing test's output, a hang to the cap, a compile error and a failing test are the code's ("").
func TestEnvironmentFailure(t *testing.T) {
	cases := []struct {
		name string
		r    Result
		env  bool
	}{
		{"missing program", Result{Exit: 127, Output: `"cargo": executable file not found in $PATH`}, true},
		{"toolchain refused", Result{Exit: 1, Output: "go: creating work dir: mkdir /var/folders/x/go-build1: operation not permitted"}, true},
		{"module download", Result{Exit: 1, Output: "go: downloading example.com/m v1.0.0\ngo: example.com/m@v1.0.0: Get \"https://proxy.golang.org/...\": dial tcp: lookup proxy.golang.org: no such host"}, true},
		{"a test's own denial", Result{Exit: 1, Output: "--- FAIL: TestWrite (0.00s)\n    w_test.go:9: open /etc/x: operation not permitted\nFAIL\nFAIL\tm\t0.01s"}, false},
		{"a test's own dial", Result{Exit: 1, Output: "--- FAIL: TestFetch (0.00s)\n    f_test.go:12: Get \"http://x\": dial tcp 127.0.0.1:1: connect: connection refused\nFAIL"}, false},
		{"a test's panic", Result{Exit: 2, Output: "panic: open /x: operation not permitted\n\ngoroutine 1 [running]:"}, false},
		{"hang to the cap", Result{Exit: -1, Stopped: "the command ran past its timeout (2m0s) and was killed"}, false},
		{"compile error", Result{Exit: 1, Output: "# example.com/w\n./x.go:3:30: undefined: c"}, false},
		{"failing test", Result{Exit: 1, Output: "--- FAIL: TestAdd (0.00s)\nFAIL"}, false},
		{"passed", Result{Exit: 0}, false},
	}
	for _, c := range cases {
		if got := EnvironmentFailure(c.r); (got != "") != c.env {
			t.Errorf("%s: %q, want environment=%v", c.name, got, c.env)
		}
	}
}
