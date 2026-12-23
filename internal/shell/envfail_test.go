package shell

import (
	"strings"
	"testing"
)

// TestEnvironmentFailure: the environment is blamed only on evidence the code cannot produce: tack's shell finding no
// program, the sandbox refusing an exec (126, operation not permitted), or the Go toolchain's own unindented "go: "
// line naming a sandbox refusal or a network fetch. The same words in a failing test's output, a hang to the cap, a
// compile error, a failing test, a wrapper script's own exit 127 and a script without its execute bit are the code's
// ("").
func TestEnvironmentFailure(t *testing.T) {
	cases := []struct {
		name string
		r    Result
		env  bool
	}{
		{"missing program", Result{Exit: 127, Output: `"cargo": executable file not found in $PATH`}, true},
		{"a wrapper script exits 127", Result{Exit: 127, Output: "./scripts/test.sh: line 3: pytest: command not found"}, false},
		{"127 with no word of why", Result{Exit: 127}, false},
		{"exec refused by the sandbox", Result{Exit: 126, Output: "bash: ./scripts/test.sh: Operation not permitted"}, true},
		{"go test could not start its test binary", Result{Exit: 1, Output: "fork/exec /var/folders/x/go-build1/b001/w.test: operation not permitted\nFAIL\texample.com/w\t0.00s"}, true},
		{"a test's own exec, indented", Result{Exit: 1, Output: "    w_test.go:9: fork/exec /bin/x: operation not permitted\nFAIL"}, false},
		{"126, the words indented in a test's output", Result{Exit: 126, Output: "    w_test.go:9: open /x: operation not permitted"}, false},
		{"a script without its execute bit", Result{Exit: 126, Output: "bash: ./scripts/test.sh: Permission denied"}, false},
		{"a go.work the sandbox cannot read", Result{Exit: 1, Output: "go: open /Users/o/tmcode/go.work: operation not permitted"}, true},
		{"toolchain refused", Result{Exit: 1, Output: "go: creating work dir: mkdir /var/folders/x/go-build1: operation not permitted"}, true},
		{"module download", Result{Exit: 1, Output: "go: downloading example.com/m v1.0.0\ngo: example.com/m@v1.0.0: Get \"https://proxy.golang.org/...\": dial tcp: lookup proxy.golang.org: no such host"}, true},
		{"a test's own denial", Result{Exit: 1, Output: "--- FAIL: TestWrite (0.00s)\n    w_test.go:9: open /etc/x: operation not permitted\nFAIL\nFAIL\tm\t0.01s"}, false},
		{"a test's own dial", Result{Exit: 1, Output: "--- FAIL: TestFetch (0.00s)\n    f_test.go:12: Get \"http://x\": dial tcp 127.0.0.1:1: connect: connection refused\nFAIL"}, false},
		{"a test's panic", Result{Exit: 2, Output: "panic: open /x: operation not permitted\n\ngoroutine 1 [running]:"}, false},
		{"hang to the cap", Result{Exit: -1, Stopped: "the command ran past its timeout (2m0s) and was killed"}, false},
		{"compile error", Result{Exit: 1, Output: "# example.com/w\n./x.go:3:30: undefined: c"}, false},
		{"failing test", Result{Exit: 1, Output: "--- FAIL: TestAdd (0.00s)\nFAIL"}, false},
		{"passed", Result{Exit: 0}, false},
		{"passed, with a go: line about the cache", Result{Exit: 0, Output: "go: failed to trim cache: open /Users/o/Library/Caches/go-build/trim.txt: operation not permitted"}, false},
	}
	for _, c := range cases {
		if got := EnvironmentFailure(c.r); (got != "") != c.env {
			t.Errorf("%s: %q, want environment=%v", c.name, got, c.env)
		}
	}
	if got := EnvironmentFailure(Result{Exit: 1, Output: "go: open /Users/o/tmcode/go.work: operation not permitted"}); !strings.Contains(got, "GOWORK=off") {
		t.Errorf("a refused go.work: %q; want it to say GOWORK=off", got)
	}
	if got := EnvironmentFailure(Result{Exit: 1, Output: "go: creating work dir: mkdir /x: operation not permitted"}); strings.Contains(got, "GOWORK") {
		t.Errorf("a refusal not about go.work: %q; want no GOWORK hint", got)
	}
}

func TestSandboxNote(t *testing.T) {
	for _, tc := range []struct {
		name     string
		r        Result
		wantNote bool
		wantLoop bool
	}{
		{"go loopback bind", Result{Exit: 1, Output: "--- FAIL: TestHTTP\n    listen tcp 127.0.0.1:0: bind: operation not permitted\nFAIL"}, true, true},
		{"dial connect", Result{Exit: 1, Output: "dial tcp 93.184.216.34:443: connect: operation not permitted"}, true, true},
		{"node listen EPERM", Result{Exit: 1, Output: "Error: listen EPERM: operation not permitted 127.0.0.1:3000"}, true, true},
		{"network unreachable", Result{Exit: 1, Output: "OSError: [Errno 51] Network is unreachable"}, true, true},
		{"fs write outside workspace", Result{Exit: 1, Output: "mkdir: /Users/owner/.npm: Operation not permitted"}, true, false},
		{"exit 0 with warning", Result{Exit: 0, Output: "open /x: operation not permitted"}, false, false},
		{"stopped by runtime check", Result{Exit: 126, Stopped: "/bin/curl was not approved", Output: "connect: operation not permitted"}, false, false},
		{"ordinary test failure", Result{Exit: 1, Output: "--- FAIL: TestAdd\n    got 2, want 3\nFAIL"}, false, false},
	} {
		got := SandboxNote(tc.r)
		if (got != "") != tc.wantNote {
			t.Errorf("%s: note=%q, wantNote=%v", tc.name, got, tc.wantNote)
			continue
		}
		if tc.wantNote && (!strings.HasPrefix(got, "[tack sandbox note:") || !strings.HasSuffix(got, "]\n")) {
			t.Errorf("%s: malformed note %q", tc.name, got)
		}
		if tc.wantLoop && !strings.Contains(got, "127.0.0.1") {
			t.Errorf("%s: network note lacks 127.0.0.1 loopback explanation: %q", tc.name, got)
		}
	}
}
