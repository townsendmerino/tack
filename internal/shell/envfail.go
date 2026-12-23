package shell

import "strings"

// EnvironmentFailure says why a failed build check is the environment's and not the code's, or "" when nothing shows
// it. A build check is a workspace's verification command run as a session would run it, and a failure this names is
// not charged to the model (`tack doctor`, [run] preflight), so it names one only on evidence that cannot come from the
// code, and never for a command that exited 0. It reads only lines at the start of a line (never indented), as the
// tools that print them write them:
//   - tack's own shell could not find the command's program: `"name": executable file not found in $PATH` with exit
//     127. A wrapper script that exits 127 because something it runs is missing is the code's: its shell says so in
//     its own words ("command not found"), and tack's shell found the script;
//   - the sandbox refused to start a program: exit 126 with an unindented "<name>: operation not permitted" line from the
//     shell that tried (EPERM, the sandbox's refusal; a script without its execute bit gives "permission denied", the
//     repository's own doing); or an unindented "fork/exec <path>: operation not permitted" line from a toolchain that
//     could not start a program it built, as go test prints for its test binary and then exits 1. A test's own failed
//     exec is indented in its output, and tack's shell returns its own failed start as an error, not as output;
//   - the Go toolchain's own error line ("go: " at the start, which go build and go test never indent) saying the
//     sandbox refused an operation or a module fetch reached for the network. A refusal naming a go.work says to build
//     with GOWORK=off: tack decides GOWORK from where a command starts, so a command that cds into a go.work's tree
//     partway is not seen (DESIGN §6.6).
//
// The same words inside a test's own output (indented, or after a file:line) are the code's. So is a command killed at
// its cap (r.Stopped): a hang is the code's unless something above says otherwise.
func EnvironmentFailure(r Result) string {
	if r.Exit == 0 && r.Stopped == "" {
		return "" // it passed: a "go:" line it printed (a cache note under the sandbox) is not a failure at all
	}
	for line := range strings.SplitSeq(r.Output, "\n") {
		low := strings.ToLower(line)
		switch {
		case r.Exit == 127 && strings.HasPrefix(line, `"`) && strings.HasSuffix(line, `": executable file not found in $PATH`):
			return "a program it needs is not installed, or not on the sandbox's PATH: " + strings.TrimSuffix(line, ": executable file not found in $PATH")
		case r.Exit != 0 && strings.HasPrefix(low, "fork/exec ") && strings.HasSuffix(low, ": operation not permitted"):
			return "the sandbox refused to start a program: " + line
		case r.Exit == 126 && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") && strings.HasSuffix(low, ": operation not permitted"):
			return "the sandbox refused to start a program: " + line
		}
		rest, ok := strings.CutPrefix(line, "go: ")
		if !ok {
			continue
		}
		low = strings.ToLower(rest)
		switch {
		case strings.Contains(low, "operation not permitted") && strings.Contains(low, "go.work"):
			return "the sandbox refused the Go toolchain a go.work outside what it may read: " + strings.TrimSpace(rest) +
				"; build with GOWORK=off, or add the go.work's directory to [sandbox] read"
		case strings.Contains(low, "operation not permitted"):
			return "the sandbox refused the Go toolchain an operation it needs: " + strings.TrimSpace(rest)
		case strings.Contains(low, "dial tcp") || strings.Contains(low, "proxy.golang.org") ||
			strings.Contains(low, "module lookup disabled") || strings.Contains(low, "no such host"):
			return "the Go toolchain tried to reach the network, which the sandbox does not allow: fetch dependencies first (go mod download)"
		}
	}
	return ""
}

// SandboxNote returns a concise trailing note when a failed command's output indicates a macOS Seatbelt network or
// filesystem denial, or "" when none is evident.
func SandboxNote(r Result) string {
	if r.Exit == 0 || r.Stopped != "" {
		return ""
	}
	low := strings.ToLower(r.Output)
	for _, pat := range []string{
		"bind: operation not permitted",
		"connect: operation not permitted",
		"sendto: operation not permitted",
		"socket: operation not permitted",
		"listen eperm",
		"connect eperm",
		"network is unreachable",
		"could not resolve host",
		"nodename nor servname provided",
		"temporary failure in name resolution",
		"getaddrinfo enotfound",
		"getaddrinfo eai_again",
	} {
		if strings.Contains(low, pat) {
			return "[tack sandbox note: tack's sandbox denies all network access, including 127.0.0.1 loopback sockets; network or local-listener failures come from the sandbox, not broken code]\n"
		}
	}
	if (strings.Contains(low, "[errno 1] operation not permitted") || strings.Contains(low, "operation not permitted (os error 1)")) &&
		(strings.Contains(low, "127.0.0.1") || strings.Contains(low, "localhost") || strings.Contains(low, "socket") ||
			strings.Contains(low, "bind") || strings.Contains(low, "connect") || strings.Contains(low, "listen") ||
			strings.Contains(low, "tcplistener") || strings.Contains(low, "tcpstream")) {
		return "[tack sandbox note: tack's sandbox denies all network access, including 127.0.0.1 loopback sockets; network or local-listener failures come from the sandbox, not broken code]\n"
	}
	if strings.Contains(low, "operation not permitted") {
		return "[tack sandbox note: \"operation not permitted\" (EPERM) indicates tack's macOS sandbox blocked access outside the workspace/$TMPDIR (or to protected .git/secret paths, or network/loopback)]\n"
	}
	return ""
}
