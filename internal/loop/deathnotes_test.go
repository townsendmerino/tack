package loop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/shell"
	"github.com/townsendmerino/tack/internal/tools"
)

// scriptShell stands in for the shell: a command containing "fail" exits 1, one containing "writes" first writes a new
// line to log.txt in the workspace, one containing "touch" writes to src.txt, and any other succeeds.
type scriptShell struct{ root string }

func (s scriptShell) Run(_ context.Context, command string, _ time.Duration) (shell.Result, error) {
	grow := func(name string) {
		f, err := os.OpenFile(filepath.Join(s.root, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			f.WriteString("line\n")
			f.Close()
		}
	}
	if strings.Contains(command, "writes") {
		grow("log.txt")
	}
	if strings.Contains(command, "touch") {
		grow("src.txt")
	}
	if strings.Contains(command, "fail") {
		return shell.Result{Output: "boom\n", Exit: 1}, nil
	}
	return shell.Result{Output: "fine\n"}, nil
}

// failures runs one turn of bash calls, one a response, with death_notes as given, and says which calls (by index) got
// the repeated-failure note.
func failures(t *testing.T, on bool, commands ...string) []int {
	t.Helper()
	var replies []goinfertest.Reply
	for i, c := range commands {
		in, _ := json.Marshal(map[string]any{"command": c, "timeout_ms": 1000 + i}) // no two calls are identical
		replies = append(replies, goinfertest.Calls("", callName(i), "bash", string(in)))
	}
	h := newHarness(t, Budget{MaxRequests: 30, MaxToolCalls: 30, MaxWall: time.Minute, MaxTokens: 256, TurnTokens: 1 << 20,
		MaxErrors: 30, SessionTokens: 1 << 20, SessionToolCalls: 100}, append(replies, goinfertest.Says("ok"))...)
	cfg := h.sess.cfg
	cfg.Tools = tools.New(tools.Options{Write: true, Shell: scriptShell{h.ws.Root()}})
	cfg.Perms = &perms.Engine{Root: h.ws.Root(), Path: os.Getenv("PATH")}
	cfg.Mode, cfg.Approve = proto.ModeAsk, &approver{answer: Approval{Allow: true}}
	cfg.DeathNotes = on
	h.sess = New(cfg)
	h.sess.Turn(context.Background(), "go")
	var noted []int
	for i := range commands {
		if strings.Contains(h.finished(callName(i)).Result, "[tack: this command has now failed") {
			noted = append(noted, i)
		}
	}
	h.checkRebuild(t)
	return noted
}

func callName(i int) string { return "b" + string(rune('a'+i)) }

// TestRepeatedFailureNote: the third failure of one command line with no file changed in between gets the note, once.
func TestRepeatedFailureNote(t *testing.T) {
	for _, c := range []struct {
		name     string
		commands []string
		want     []int
	}{
		{"the third failure, not the fourth", []string{"go fail", "go fail", "go fail", "go fail"}, []int{2}},
		{"spacing and comments are not the line", []string{"go fail", "go   fail # again", "go fail"}, []int{2}},
		{"another line between", []string{"go fail", "ls", "go fail", "pwd", "go fail"}, []int{4}},
		{"a file changed between", []string{"go fail", "go fail", "touch", "go fail", "go fail"}, nil},
		{"three after the change", []string{"go fail", "touch", "go fail", "go fail", "go fail"}, []int{4}},
		{"what the command writes itself is not between", []string{"go fail writes", "go fail writes", "go fail writes"}, []int{2}},
		{"different lines", []string{"go fail a", "go fail b", "go fail a && true", "go fail a || true", "go fail a"}, nil},
	} {
		if got := failures(t, true, c.commands...); !slices.Equal(got, c.want) {
			t.Errorf("%s: noted calls %v, want %v", c.name, got, c.want)
		}
	}
	if got := failures(t, false, "go fail", "go fail", "go fail"); got != nil {
		t.Errorf("death_notes off: noted calls %v", got)
	}
}

// TestStallNote: through the real shell, a command that prints and then goes silent until its timeout gets the note; one
// that prints steadily until then does not, and neither does one with the setting off.
func TestStallNote(t *testing.T) {
	for _, c := range []struct {
		name, command string
		on, want      bool
	}{
		{"silent", "echo start; sleep 30", true, true},
		{"steady", "while true; do echo tick; sleep 0.1; done", true, false},
		{"off", "echo start; sleep 30", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in, _ := json.Marshal(map[string]any{"command": c.command, "timeout_ms": 3000})
			h := bashHarness(t, proto.ModeAsk, &approver{answer: Approval{Allow: true}},
				goinfertest.Calls("", "b1", "bash", string(in)), goinfertest.Says("ok"))
			h.sess.cfg.DeathNotes = c.on
			h.sess.Turn(context.Background(), "go")
			result := h.finished("b1").Result
			if !strings.Contains(result, "ran past its timeout") {
				t.Fatalf("the command did not time out: %q", result)
			}
			if got := strings.Contains(result, "[tack: stalled: "); got != c.want {
				t.Errorf("the stall note: %v, want %v\n%s", got, c.want, result)
			}
			if c.want && !strings.Contains(result, "unless it holds its output until it ends") {
				t.Errorf("the note does not say when a longer timeout would help:\n%s", result)
			}
			if c.want && StripNotes(result) == result {
				t.Errorf("StripNotes leaves the note: %q", result)
			}
		})
	}
}
