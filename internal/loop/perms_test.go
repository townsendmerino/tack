package loop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/shell"
	"github.com/townsendmerino/tack/internal/testgit"
	"github.com/townsendmerino/tack/internal/tools"
)

type approver struct {
	answer Approval
	// answerFor, when set, makes the answer from the rules the question shows (PermissionRequested.Rules).
	answerFor func(shown []string) Approval
	asked     []proto.PermissionRequested
}

func (a *approver) Approve(_ context.Context, req proto.PermissionRequested) (Approval, error) {
	a.asked = append(a.asked, req)
	if a.answerFor != nil {
		return a.answerFor(req.Rules), nil
	}
	return a.answer, nil
}

// permHarness is newHarness with the write tools, a permission engine in mode, and an approver (nil: no one attached).
func permHarness(t *testing.T, mode proto.Mode, ap Approver, withEngine bool, replies ...goinfertest.Reply) *harness {
	t.Helper()
	h := newHarness(t, Budget{}, replies...)
	cfg := h.sess.cfg
	cfg.Tools = tools.New(tools.Options{Write: true})
	cfg.Mode, cfg.Approve = mode, ap
	if withEngine {
		cfg.Perms = &perms.Engine{Root: h.ws.Root(), Path: os.Getenv("PATH")}
	}
	h.sess = New(cfg)
	return h
}

// readThenEdit is a model that reads the file and then edits it.
func readThenEdit() []goinfertest.Reply {
	return []goinfertest.Reply{
		goinfertest.Calls("", "r1", "read", `{"path":"mcp/token_budget.go"}`),
		goinfertest.Calls("", "e1", "edit", `{"path":"mcp/token_budget.go","old_string":"func applyTokenBudget() {}","new_string":"func applyTokenBudget() int { return 0 }"}`),
		goinfertest.Says("done"),
	}
}

func (h *harness) file(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.ws.Root(), "mcp", "token_budget.go"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (h *harness) finished(id string) proto.ToolFinished {
	for _, p := range h.payloads(proto.EvToolFinished) {
		if f := p.(proto.ToolFinished); f.ID == id {
			return f
		}
	}
	return proto.ToolFinished{}
}

// TestHeadlessAskRefusesWithGuidance: in ask mode with no one attached, the edit is requested, refused as no_user,
// answered with a denied result that says what to do, and the file is untouched. The read records no decision.
func TestHeadlessAskRefusesWithGuidance(t *testing.T) {
	h := permHarness(t, proto.ModeAsk, nil, true, readThenEdit()...)
	h.sess.Turn(context.Background(), "change it")
	if req := h.payloads(proto.EvPermissionRequested); len(req) != 1 || req[0].(proto.PermissionRequested).Tool != "edit" {
		t.Fatalf("requests %+v", req)
	}
	res := h.payloads(proto.EvPermissionResolved)
	if len(res) != 1 || res[0].(proto.PermissionResolved).By != proto.DecidedByNoUser || res[0].(proto.PermissionResolved).Decision != proto.DecisionDeny {
		t.Fatalf("resolutions %+v", res)
	}
	if f := h.finished("e1"); f.Outcome != proto.OutcomeDenied || !strings.Contains(f.Result, "no one is attached") {
		t.Fatalf("edit result %+v", f)
	}
	if strings.Contains(h.file(t), "return 0") {
		t.Fatal("the refused edit changed the file")
	}
	h.checkRebuild(t)
}

// TestUserApproves: the approver sees the request, allows it once, and the edit runs after its decision is recorded.
func TestUserApproves(t *testing.T) {
	ap := &approver{answer: Approval{Allow: true}}
	h := permHarness(t, proto.ModeAsk, ap, true, readThenEdit()...)
	h.sess.Turn(context.Background(), "change it")
	if len(ap.asked) != 1 || ap.asked[0].Tool != "edit" || ap.asked[0].Mode != proto.ModeAsk {
		t.Fatalf("asked %+v", ap.asked)
	}
	if f := h.finished("e1"); f.Outcome != proto.OutcomeOK || !strings.Contains(h.file(t), "return 0") {
		t.Fatalf("approved edit %+v; file %q", f, h.file(t))
	}
	// The decision is recorded before the tool starts, and the edit's pre-image checkpoint between them.
	got := strings.Join(h.types(), " ")
	if !strings.Contains(got, "permission.requested permission.resolved checkpoint tool.started") {
		t.Fatalf("events in order: %s", got)
	}
}

// TestModesThroughTheLoop: edits mode allows the edit without asking; plan mode refuses it; a session whose tools can
// write but has no engine refuses it rather than run it unchecked.
func TestModesThroughTheLoop(t *testing.T) {
	h := permHarness(t, proto.ModeEdits, nil, true, readThenEdit()...)
	h.sess.Turn(context.Background(), "change it")
	if len(h.payloads(proto.EvPermissionRequested)) != 0 || h.finished("e1").Outcome != proto.OutcomeOK {
		t.Fatalf("edits mode: requests %v, edit %+v", h.payloads(proto.EvPermissionRequested), h.finished("e1"))
	}
	if r := h.payloads(proto.EvPermissionResolved); len(r) != 1 || r[0].(proto.PermissionResolved).By != proto.DecidedByMode {
		t.Fatalf("edits mode resolution %+v", r)
	}

	h = permHarness(t, proto.ModePlan, &approver{answer: Approval{Allow: true}}, true, readThenEdit()...)
	h.sess.Turn(context.Background(), "change it")
	if f := h.finished("e1"); f.Outcome != proto.OutcomeDenied || !strings.Contains(f.Result, "plan mode") {
		t.Fatalf("plan mode edit %+v", f)
	}

	h = permHarness(t, proto.ModeAuto, nil, false, readThenEdit()...)
	h.sess.Turn(context.Background(), "change it")
	if f := h.finished("e1"); f.Outcome != proto.OutcomeDenied || !strings.Contains(f.Result, "no permission engine") ||
		strings.Contains(h.file(t), "return 0") {
		t.Fatalf("no engine: edit %+v", f)
	}
}

// TestSessionApprovalSkipsTheNextQuestion: allowing edit for the session asks once and records what was added.
func TestSessionApprovalSkipsTheNextQuestion(t *testing.T) {
	ap := &approver{answer: Approval{Allow: true, Session: true}}
	replies := append(readThenEdit()[:2],
		goinfertest.Calls("", "e2", "edit", `{"path":"mcp/token_budget.go","old_string":"return 0","new_string":"return 1"}`),
		goinfertest.Says("done"))
	h := permHarness(t, proto.ModeAsk, ap, true, replies...)
	h.sess.Turn(context.Background(), "change it twice")
	if len(ap.asked) != 1 || h.finished("e2").Outcome != proto.OutcomeOK || !strings.Contains(h.file(t), "return 1") {
		t.Fatalf("asked %d times; second edit %+v", len(ap.asked), h.finished("e2"))
	}
	r := h.payloads(proto.EvPermissionResolved)
	if first := r[0].(proto.PermissionResolved); first.Scope != "session" || first.RuleAdded != "tool edit" {
		t.Fatalf("first resolution %+v", first)
	}
	if second := r[1].(proto.PermissionResolved); second.By != proto.DecidedByUser || second.Decision != proto.DecisionAllow {
		t.Fatalf("second resolution %+v", second)
	}
}

// With TACK_SHELL_CHILD=1 this test binary is `tack shell`, so bash runs through the real child.
func TestMain(m *testing.M) {
	if os.Getenv("TACK_SHELL_CHILD") == "1" {
		os.Exit(shell.Child(os.Stdin, os.Stdout, os.NewFile(3, "reply")))
	}
	testgit.Isolate()
	os.Exit(m.Run())
}

// bashHarness is permHarness with bash over a real shell session, outside the sandbox (as every session is until P1
// step 2c).
func bashHarness(t *testing.T, mode proto.Mode, ap Approver, replies ...goinfertest.Reply) *harness {
	t.Helper()
	h := newHarness(t, Budget{}, replies...)
	cfg := h.sess.cfg
	cfg.Perms = &perms.Engine{Root: h.ws.Root(), Path: os.Getenv("PATH")}
	sh := &shell.Session{Exe: os.Args[0], Engine: cfg.Perms, Env: []string{"TACK_SHELL_CHILD=1"}}
	cfg.Tools = tools.New(tools.Options{Write: true, Shell: sh})
	cfg.Mode, cfg.Approve = mode, ap
	h.sess = New(cfg)
	return h
}

// TestBashThroughTheLoop: outside the sandbox every command asks; approved, it runs in the real child and its output is
// the result; in auto mode it is refused without running.
func TestBashThroughTheLoop(t *testing.T) {
	call := goinfertest.Calls("", "b1", "bash", `{"command":"echo made > note.txt && cat note.txt"}`)
	ap := &approver{answer: Approval{Allow: true}}
	h := bashHarness(t, proto.ModeAsk, ap, call, goinfertest.Says("done"))
	h.sess.Turn(context.Background(), "make a note")
	if len(ap.asked) != 1 || ap.asked[0].Command != "echo made > note.txt && cat note.txt" ||
		!strings.Contains(strings.Join(ap.asked[0].Reasons, ";"), "every command asks") || len(ap.asked[0].Parsed) != 2 {
		t.Fatalf("asked %+v", ap.asked)
	}
	if f := h.finished("b1"); f.Outcome != proto.OutcomeOK || f.Result != "made\n" {
		t.Fatalf("bash result %+v", f)
	}

	h = bashHarness(t, proto.ModeAuto, nil, call, goinfertest.Says("done"))
	h.sess.Turn(context.Background(), "make a note")
	if f := h.finished("b1"); f.Outcome != proto.OutcomeDenied || !strings.Contains(f.Result, "auto mode runs no shell commands") {
		t.Fatalf("auto outside the sandbox %+v", f)
	}
	if _, err := os.Stat(filepath.Join(h.ws.Root(), "note.txt")); err == nil {
		t.Fatal("the refused command ran")
	}
}

// TestToolOutputIsRedacted: a credential in a tool's output is replaced before the model, the log or the blob store
// sees it, and tool.finished names its kind. (The token is made up, in GitHub's shape.)
func TestToolOutputIsRedacted(t *testing.T) {
	token := "ghp_" + strings.Repeat("a1B2", 9)
	h := newHarness(t, Budget{}, goinfertest.Calls("", "g1", "grep", `{"pattern":"TOKEN"}`), goinfertest.Says("ok"))
	os.WriteFile(filepath.Join(h.ws.Root(), "config.go"), []byte("const TOKEN = \""+token+"\"\n"+strings.Repeat("// filler TOKEN line\n", 50)), 0o644)
	h.sess.cfg.MaxResultBytes = 200 // long enough to go to the blob store too
	h.sess.Turn(context.Background(), "find the token")
	f := h.finished("g1")
	if strings.Contains(f.Result, token) || !strings.Contains(f.Result, "[redacted: GitHub token]") ||
		len(f.Redacted) != 1 || f.Redacted[0] != "GitHub token" {
		t.Fatalf("result %+v", f)
	}
	if !f.Truncated {
		t.Fatal("the output was not long enough to reach the blob store")
	}
	if full, _ := h.st.Blobs.Get(f.Blob); strings.Contains(string(full), token) {
		t.Fatal("the blob store holds the token")
	}
	evs, _ := h.st.Events("s_test", 0)
	for _, ev := range evs {
		if strings.Contains(string(ev.Payload), token) {
			t.Fatalf("the log holds the token in %s", ev.Type)
		}
	}
}

// Through the loop in auto, what asks in every mode reaches the approver, and with no one attached it is refused, with a
// reason the model can use, and nothing runs or changes. What isn't on the list runs without a question.
func TestDestroyedWorkAsksInAuto(t *testing.T) {
	setup := func(ap Approver, sh *buildShell, replies ...goinfertest.Reply) *harness {
		h := permHarness(t, proto.ModeAuto, ap, true, replies...)
		cfg := h.sess.cfg
		cfg.Tools = tools.New(tools.Options{Write: true, Shell: sh})
		cfg.Perms.Sandboxed = true
		h.sess = New(cfg)
		return h
	}
	run := func(h *harness) {
		t.Helper()
		if _, err := h.sess.Turn(context.Background(), "go"); err != nil {
			t.Fatal(err)
		}
	}
	bash := func(id, command string) goinfertest.Reply {
		return goinfertest.Calls("", id, "bash", fmt.Sprintf(`{"command":%q}`, command))
	}
	t.Run("no one attached", func(t *testing.T) {
		sh := &buildShell{}
		h := setup(nil, sh, bash("b1", "git reset --hard"), bash("b2", "git status"),
			goinfertest.Calls("", "w1", "write", `{"path":"CLAUDE.md","content":"new orders"}`), goinfertest.Says("done"))
		os.WriteFile(filepath.Join(h.ws.Root(), "CLAUDE.md"), []byte("orders"), 0o644)
		run(h)
		for _, id := range []string{"b1", "w1"} {
			f := h.finished(id)
			if f.Outcome != proto.OutcomeDenied || !strings.Contains(f.Result, "needs the user's approval") {
				t.Fatalf("%s: %+v", id, f)
			}
		}
		if !strings.Contains(h.finished("b1").Result, "reset --hard") || !strings.Contains(h.finished("w1").Result, "instruction file") {
			t.Fatalf("no reason: %q, %q", h.finished("b1").Result, h.finished("w1").Result)
		}
		if len(sh.ran) != 1 || sh.ran[0] != "git status" {
			t.Fatalf("ran %q, want only git status", sh.ran)
		}
		if b, _ := os.ReadFile(filepath.Join(h.ws.Root(), "CLAUDE.md")); string(b) != "orders" {
			t.Fatalf("the instruction file changed: %q", b)
		}
	})
	t.Run("the user approves", func(t *testing.T) {
		sh := &buildShell{}
		ap := &approver{answer: Approval{Allow: true}}
		h := setup(ap, sh, bash("b1", "git reset --hard"), bash("b2", "git status"), goinfertest.Says("done"))
		run(h)
		if len(ap.asked) != 1 || ap.asked[0].Command != "git reset --hard" || !strings.Contains(strings.Join(ap.asked[0].Reasons, ";"), "reset --hard") {
			t.Fatalf("asked %+v", ap.asked)
		}
		if len(sh.ran) != 2 {
			t.Fatalf("ran %q", sh.ran)
		}
	})
	t.Run("the user declines", func(t *testing.T) {
		sh := &buildShell{}
		h := setup(&approver{}, sh, bash("b1", "git reset --hard"), goinfertest.Says("done"))
		run(h)
		if len(sh.ran) != 0 || h.finished("b1").Outcome != proto.OutcomeDenied {
			t.Fatalf("ran %q, %+v", sh.ran, h.finished("b1"))
		}
	})
}

// TestAUserApprovedEditIsNotTolerated: with edit tolerances on, an edit whose old_string matches only with whitespace
// ignored applies where the mode allowed it (auto and edits mode, where no one is asked) and fails closed on every
// approval the user gave: a yes at the question, allow-for-session (the approved call and the next, which is not asked),
// and a rule added from the question. What runs is the exact text the question showed, or nothing.
func TestAUserApprovedEditIsNotTolerated(t *testing.T) {
	const orig = "package mcp\n\nfunc applyTokenBudget() {}\n"
	const loose = `{"path":"mcp/token_budget.go","old_string":"func applyTokenBudget( ) {}","new_string":"func applyTokenBudget() int { return 0 }"}`
	edits := func(n int) []goinfertest.Reply {
		r := []goinfertest.Reply{goinfertest.Calls("", "r1", "read", `{"path":"mcp/token_budget.go"}`)}
		for i := range n {
			r = append(r, goinfertest.Calls("", fmt.Sprintf("e%d", i+1), "edit", loose))
		}
		return append(r, goinfertest.Says("done"))
	}
	ruleFromQuestion := func(shown []string) Approval {
		if len(shown) == 0 {
			return Approval{Allow: true, Session: true}
		}
		return Approval{Allow: true, Session: true, Rule: shown[0]}
	}
	for _, c := range []struct {
		name    string
		mode    proto.Mode
		ap      *approver
		n       int  // edit calls
		applied bool // the file changed
		asked   int
	}{
		{"auto", proto.ModeAuto, &approver{}, 1, true, 0},
		{"edits", proto.ModeEdits, &approver{}, 1, true, 0},
		{"a yes", proto.ModeAsk, &approver{answer: Approval{Allow: true}}, 1, false, 1},
		{"allow for the session", proto.ModeAsk, &approver{answer: Approval{Allow: true, Session: true}}, 2, false, 1},
		{"a rule from the question", proto.ModeAsk, &approver{answerFor: ruleFromQuestion}, 2, false, 1},
	} {
		h := permHarness(t, c.mode, c.ap, true, edits(c.n)...)
		cfg := h.sess.cfg
		cfg.Tools = tools.New(tools.Options{Write: true, EditTolerances: true})
		h.sess = New(cfg)
		h.sess.Turn(context.Background(), "change it")
		if applied := h.file(t) != orig; applied != c.applied || len(c.ap.asked) != c.asked {
			t.Errorf("%s: applied %v, asked %d; want %v, %d; results %+v %+v", c.name, applied, len(c.ap.asked), c.applied, c.asked,
				h.finished("e1"), h.finished("e2"))
		}
	}
}
