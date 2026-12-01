package shell

import "strings"

// EnvironmentFailure says why a failed build check is the environment's and not the code's, or "" when nothing shows it.
// A build check is a workspace's verification command run as a session would run it, and a failure this names is not
// charged to the model (`tack doctor`, [run] preflight), so it names one only on evidence that cannot come from the
// code. It reads only lines at the start of a line (never indented), as the tools that print them write them:
//   - tack's own shell could not find the command's program: `"name": executable file not found in $PATH` with exit
//     127. A wrapper script that exits 127 because something it runs is missing is the code's: its shell says so in
//     its own words ("command not found"), and tack's shell found the script;
//   - the sandbox refused to start a program: exit 126 with "operation not permitted" (EPERM, the sandbox's refusal;
//     a script without its execute bit gives "permission denied", the repository's own doing), or tack's shell's own
//     `fork/exec <path>: operation not permitted`;
//   - the Go toolchain's own error line ("go: " at the start, which go build and go test never indent) saying the
//     sandbox refused an operation or a module fetch reached for the network.
//
// The same words inside a test's own output (indented, or after a file:line) are the code's. So is a command killed at
// its cap (r.Stopped): a hang is the code's unless something above says otherwise.
func EnvironmentFailure(r Result) string {
	for line := range strings.SplitSeq(r.Output, "\n") {
		low := strings.ToLower(line)
		switch {
		case r.Exit == 127 && strings.HasPrefix(line, `"`) && strings.HasSuffix(line, `": executable file not found in $PATH`):
			return "a program it needs is not installed, or not on the sandbox's PATH: " + strings.TrimSuffix(line, ": executable file not found in $PATH")
		case strings.HasPrefix(low, "fork/exec ") && strings.HasSuffix(low, ": operation not permitted"):
			return "the sandbox refused to start a program: " + line
		case r.Exit == 126 && strings.Contains(low, "operation not permitted"):
			return "the sandbox refused to start a program: " + strings.TrimSpace(line)
		}
		rest, ok := strings.CutPrefix(line, "go: ")
		if !ok {
			continue
		}
		low = strings.ToLower(rest)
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
