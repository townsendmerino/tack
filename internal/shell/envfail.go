package shell

import "strings"

// EnvironmentFailure says why a failed build check is the environment's and not the code's, or "" when nothing marks it
// so. A build check is a workspace's verification command run as a session would run it: a failure it names is not
// charged to the model (`tack doctor`, [run] preflight). It reads only r: a missing program (exit 127, the
// interpreter's "not found"), the sandbox refusing an operation, a toolchain trying to reach the network, which the
// sandbox does not allow, and a command killed at its cap. A compile error or a failing test returns "".
func EnvironmentFailure(r Result) string {
	out := strings.ToLower(r.Output)
	switch {
	case r.Stopped != "":
		return r.Stopped
	case r.Exit == 127:
		return "a program it needs is not installed, or not on the sandbox's PATH"
	case strings.Contains(out, "operation not permitted") || strings.Contains(out, "sandbox-exec") ||
		strings.Contains(out, "deny("):
		return "the sandbox refused an operation it needs"
	case strings.Contains(out, "dial tcp") || strings.Contains(out, "proxy.golang.org") ||
		strings.Contains(out, "module lookup disabled") || strings.Contains(out, "could not resolve host") ||
		strings.Contains(out, "temporary failure in name resolution"):
		return "it tried to reach the network, which the sandbox does not allow: fetch dependencies first (go mod download)"
	}
	return ""
}
