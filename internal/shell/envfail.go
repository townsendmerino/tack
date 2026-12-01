package shell

import "strings"

// EnvironmentFailure says why a failed build check is the environment's and not the code's, or "" when nothing shows it.
// A build check is a workspace's verification command run as a session would run it, and a failure this names is not
// charged to the model (`tack doctor`, [run] preflight), so it names one only on evidence that cannot come from the
// code:
//   - exit 127: the shell found no such program, so the command itself never ran (a program a test starts that is
//     missing fails the test, and go test exits 1);
//   - a line the Go toolchain itself printed ("go: " at the start of a line, which go build and go test use for their
//     own errors and never indent) saying the sandbox refused an operation or a module fetch reached for the network.
//
// The same words inside a test's own output (indented, or after a file:line) are the code's. So is a command killed at
// its cap (r.Stopped): a hang is the code's unless something above says otherwise.
func EnvironmentFailure(r Result) string {
	if r.Exit == 127 {
		return "a program it needs is not installed, or not on the sandbox's PATH"
	}
	for line := range strings.SplitSeq(r.Output, "\n") {
		rest, ok := strings.CutPrefix(line, "go: ")
		if !ok {
			continue
		}
		low := strings.ToLower(rest)
		switch {
		case strings.Contains(low, "operation not permitted"):
			return "the sandbox refused the Go toolchain an operation it needs: " + strings.TrimSpace(rest)
		case strings.Contains(low, "dial tcp") || strings.Contains(low, "proxy.golang.org") ||
			strings.Contains(low, "module lookup disabled") || strings.Contains(low, "no such host"):
			return "the Go toolchain tried to reach the network, which the sandbox does not allow: fetch dependencies first (go mod download)"
		}
	}
	return ""
}
