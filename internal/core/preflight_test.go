package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/shell"
)

// TestPreflightThroughTheCore: Options.Preflight reaches the session's loop and runs the workspace's build check in the
// session's own shell, once, before the first request. A failure the environment caused (exit 127, a missing
// toolchain) is recorded and ends the turn "environment" with no request; one the code caused, or a pass, is recorded
// and the turn goes on. Off, or in a workspace with no build check, nothing runs and nothing is recorded.
func TestPreflightThroughTheCore(t *testing.T) {
	goWS := func() string {
		ws := gitWorkspace(t, "")
		os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module a\n"), 0o644)
		return ws
	}
	cases := []struct {
		name      string
		on        bool
		ws        string
		exit      int
		outcome   string // "" when no preflight event is recorded
		stop      string
		requested bool
	}{
		{"environment", true, goWS(), 127, proto.PreflightEnvironment, proto.StopEnvironment, false},
		{"code", true, goWS(), 1, proto.PreflightFailed, proto.StopDone, true},
		{"passed", true, goWS(), 0, proto.PreflightPassed, proto.StopDone, true},
		{"off", false, goWS(), 127, "", proto.StopDone, true},
		{"no build check", true, gitWorkspace(t, ""), 127, "", proto.StopDone, true},
	}
	for _, c := range cases {
		var ran []string
		evs, _ := editTurn(t, c.ws, func(o *Options) {
			o.Preflight = c.on
			o.Edit = func(root string, _ sandbox.Target) (EditKit, error) {
				out := ""
				if c.exit == 127 { // tack's shell found no go: the environment's (shell.EnvironmentFailure)
					out = `"go": executable file not found in $PATH`
				}
				return EditKit{Shell: scriptShell{exit: c.exit, out: out, ran: &ran}, Engine: &perms.Engine{Root: root, Sandboxed: true}}, nil
			}
		}, goinfertest.Calls("", "d", "done", `{"reason":"x"}`), goinfertest.Calls("", "d2", "done", `{"reason":"x"}`)) // a second done: one with no change is refused once
		var got []proto.Preflight
		stop, requested := "", false
		for _, ev := range evs {
			v, _ := ev.Decode()
			switch p := v.(type) {
			case proto.Preflight:
				got = append(got, p)
			case proto.TurnEnd:
				stop = p.StopReason
			case proto.RequestSent:
				requested = true
			}
		}
		if stop != c.stop || requested != c.requested {
			t.Errorf("%s: stop %q, requested %v; want %q, %v", c.name, stop, requested, c.stop, c.requested)
		}
		switch {
		case c.outcome == "" && (len(got) != 0 || slices.Contains(ran, "go build -o /dev/null ./...")):
			t.Errorf("%s: preflight ran: %+v, %q", c.name, got, ran)
		case c.outcome != "" && (len(got) != 1 || got[0].Outcome != c.outcome || got[0].Command != "go build -o /dev/null ./..." ||
			len(ran) == 0 || ran[0] != "go build -o /dev/null ./..."):
			t.Errorf("%s: recorded %+v, ran %q; want one %s check run first", c.name, got, ran, c.outcome)
		}
	}
}

// TestPreflightRunsTheDeclaredCheck: preflight runs the workspace's declared build check (Options.VerifyBuild), never
// its [[verify]] commands, which may be the task's tests: with only a test suite declared, a Go workspace gets Go's build
// and a workspace that is not Go gets no check at all.
func TestPreflightRunsTheDeclaredCheck(t *testing.T) {
	goWS := func() string {
		ws := gitWorkspace(t, "")
		if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	for _, c := range []struct {
		name, ws, build, want string // want: the command run, "" for none
	}{
		{"declared build", gitWorkspace(t, ""), "make build", "make build"},
		{"a suite only, Go", goWS(), "", "go build -o /dev/null ./..."},
		{"a suite only, not Go", gitWorkspace(t, ""), "", ""},
	} {
		var ran []string
		evs, _ := editTurn(t, c.ws, func(o *Options) {
			o.Preflight = true
			o.VerifyCommands = func(string) []string { return []string{"make test"} }
			o.VerifyBuild = func(string) string { return c.build }
			o.Edit = func(root string, _ sandbox.Target) (EditKit, error) {
				return EditKit{Shell: scriptShell{ran: &ran}, Engine: &perms.Engine{Root: root, Sandboxed: true}}, nil
			}
		}, goinfertest.Calls("", "d", "done", `{"reason":"x"}`), goinfertest.Calls("", "d2", "done", `{"reason":"x"}`))
		var got []string
		for _, ev := range evs {
			if v, _ := ev.Decode(); ev.Type == proto.EvPreflight {
				got = append(got, v.(proto.Preflight).Command)
			}
		}
		if slices.Contains(ran, "make test") {
			t.Errorf("%s: preflight ran the test suite: %q", c.name, ran)
		}
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || got[0] != c.want) {
			t.Errorf("%s: recorded %q, ran %q; want %q", c.name, got, ran, c.want)
		}
	}
}

// errShell fails every command with err, as a shell killed by its context does.
type errShell struct{ err error }

func (s errShell) Run(context.Context, string, time.Duration) (shell.Result, error) {
	return shell.Result{Exit: -1}, s.err
}

// TestPreflightCheckCancelledIsNoResult: a check whose context was cancelled is no result at all, not the environment's
// failure, though the shell's error would otherwise read as one.
func TestPreflightCheckCancelledIsNoResult(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check := preflightCheck(errShell{context.Canceled}, ws, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if p := check(ctx); p != (proto.Preflight{}) {
		t.Fatalf("cancelled: %+v", p)
	}
	if p := check(context.Background()); p.Outcome != proto.PreflightEnvironment {
		t.Fatalf("not cancelled, the shell failing: %+v", p)
	}
}
