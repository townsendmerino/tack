// Command tack is the single binary for tack's CLI, TUI, daemon and ACP adapter (DESIGN §4.1, §10).
package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/townsendmerino/tack/internal/shell"
)

// version is set at build time with -ldflags "-X main.version=…".
var version = "0.0.0-dev"

func main() {
	os.Exit(dispatch(os.Args[1:], os.Stdout, os.Stderr))
}

func dispatch(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-mode") || strings.HasPrefix(args[0], "--mode") {
		return tuiMain(args, stdout, stderr)
	}
	switch args[0] {
	case "run":
		return runCmd(args[1:], stdout, stderr)
	case "fix":
		return fixCmd(args[1:], stdout, stderr)
	case "eval":
		return evalCmd(args[1:], stdout, stderr)
	case "daemon":
		return daemonCmd(args[1:], stdout, stderr)
	case "serve":
		return serveCmd(args[1:], stdout, stderr)
	case "halt":
		return haltCmd(args[1:], stdout, stderr)
	case "resume":
		return resumeCmd(args[1:], stdout, stderr)
	case "usage":
		return usageCmd(args[1:], stdout, stderr)
	case "doctor":
		return doctorCmd(args[1:], stdout, stderr)
	case "rewind":
		return rewindCmd(args[1:], stdout, stderr)
	case "trust":
		return trustCmd(args[1:], stdout, stderr)
	case "servers":
		return serversCmd(args[1:], stdout, stderr)
	case "sessions":
		return sessionsCmd(args[1:], stdout, stderr)
	case "models":
		return modelsCmd(args[1:], stdout, stderr)
	case "trace":
		return traceCmd(args[1:], stdout, stderr)
	case "shell":
		// Internal: the child internal/shell.Session starts for each bash command. It reads its request on stdin and
		// writes its reply to fd 3; it is not for people.
		return shell.Child(os.Stdin, stdout, os.NewFile(3, "reply"))
	case "version", "--version":
		fmt.Fprintln(stdout, "tack", version)
		return 0
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	}
	fmt.Fprintf(stderr, "tack: unknown command %q\n", args[0])
	usage(stderr)
	return 2
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage:
  tack [-mode plan|ask|edits|auto]  the terminal screen, over the daemon (a terminal only; plan mode unless
                                  -mode or [session] mode in config.toml says otherwise)
  tack run [flags] "<question>"   answer a question about a repository (read-only tools)
  tack fix [-task TEXT] "<test command>"
                                  make a failing test pass: an edit task (macOS) whose done check is that test; exit 0
                                  when it passes after, unchanged; else the session's own exit code, or 10
  tack eval models -manifest FILE -out DIR [-arm NAME] [-fit-only]
                                  E0, the model survey (docs/measurements/e0-preregistration-2026-10-16.md)
  tack daemon run|start|stop|status|logs|install|uninstall [-config FILE] | --fake <fixture> [-state-dir DIR]
                                  the daemon: foreground, detached, stop, status, logs, LaunchAgent, or fake fixture replay
  tack serve [-detach] [-config FILE]
                                  the on-demand model server, on the box with the GPU ([serve] in the config)
  tack halt [-reason TEXT]        stop every running turn and command; refuse new turns
  tack resume                     lift a halt
  tack usage [-since 7d|DATE|all] [-utc] [-config PATH]
                                  the usage table: requests and tokens by day and model server
  tack trace [-json] [-html FILE] [-config FILE] <session>
                                  per-turn span waterfall (text, JSON, or self-contained HTML) from a session's log
  tack rewind [-yes [-no-undo]] <session> [seq]
                                  list a session's checkpoints, or put the files back as they were at one
  tack trust [-yes DIGEST] [path] show a repository's .tack/config.toml and its digest; -yes DIGEST trusts that file
  tack sessions list|show|attach|fork|export [flags] [args]
                                  list, inspect, attach to, fork, or export sessions as markdown
  tack models list [-server NAME] [-config FILE]
                                  list models served by configured servers
  tack servers list|add [flags]   list or add configured model servers
  tack doctor [-workspace DIR] [-load] [-cap 2m] [-config FILE]
                                  check tack can work here: config, halt, daemon, servers, ken, instructions, sandbox, build
  tack version
`)
}
