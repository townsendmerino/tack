package loop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/tools"
)

// scriptHarness is newHarness with code mode, and read_output over the store.
func scriptHarness(t *testing.T, b Budget, replies ...goinfertest.Reply) *harness {
	t.Helper()
	h := newHarness(t, b, replies...)
	h.sess.cfg.Tools = tools.New(tools.Options{CodeMode: true, Blobs: h.st.Blobs})
	h.sess = New(h.sess.cfg)
	return h
}

func scriptInput(script string) string {
	in, _ := json.Marshal(map[string]string{"script": script})
	return string(in)
}

func scriptCall(id, script string) goinfertest.Reply {
	return goinfertest.Calls("", id, tools.ScriptTool, scriptInput(script))
}

var handleRe = regexp.MustCompile(`read_output with handle "([^"]+)" pages their whole outputs\]$`)

// storedOutputs is the blob a script call's note names; the test fails without one.
func storedOutputs(t *testing.T, h *harness, fin proto.ToolFinished) string {
	t.Helper()
	m := handleRe.FindStringSubmatch(fin.Result)
	if m == nil {
		t.Fatalf("no note with a handle at the end of %q", fin.Result)
	}
	b, err := h.st.Blobs.Get(m[1])
	if err != nil {
		t.Fatalf("the stored outputs: %v", err)
	}
	return string(b)
}

// TestAScriptCallThroughTheLoop: the model sees only what the script printed and a note naming the stored outputs; the
// stored outputs hold every call's result; the call records its inner calls; and the log rebuilds the request.
func TestAScriptCallThroughTheLoop(t *testing.T) {
	h := scriptHarness(t, Budget{},
		scriptCall("s1", "a = read(path=\"mcp/token_budget.go\")\ng = grep(pattern=\"applyTokenBudget\")\nf = glob(pattern=\"**/*.go\")\nprint(\"defined\" if \"func applyTokenBudget\" in a else \"missing\")\n"),
		goinfertest.Says("done"))
	if _, err := h.sess.Turn(context.Background(), "is it defined?"); err != nil {
		t.Fatal(err)
	}
	fin := h.finished("s1")
	if fin.Outcome != proto.OutcomeOK || fin.Calls != 3 || !strings.HasPrefix(fin.Result, "defined\n\n[tack: the script made 3 calls;") {
		t.Fatalf("tool.finished %+v", fin)
	}
	if strings.Contains(string(h.script.Requests[1]), "func applyTokenBudget() {}") {
		t.Error("the whole read reached the model")
	}
	out := storedOutputs(t, h, fin)
	for _, want := range []string{"### read ", "func applyTokenBudget() {}", "### grep ", "### glob "} {
		if !strings.Contains(out, want) {
			t.Errorf("the stored outputs lack %q", want)
		}
	}
	h.checkRebuild(t)
}

// TestAScriptsCallsAreChargedToTheTurn: a script's inner calls are charged to the turn's own count as they run. With 4
// tool calls allowed, a script of 3 (4 with itself) uses them all, so a read in the same response after it is refused
// over the turn's budget.
func TestAScriptsCallsAreChargedToTheTurn(t *testing.T) {
	b := testBudget
	b.MaxToolCalls = 4
	h := scriptHarness(t, b, goinfertest.Calls("",
		"s1", tools.ScriptTool, scriptInput("for i in range(3):\n    read(path=\"mcp/token_budget.go\")\nprint(\"read\")\n"),
		"r1", "read", `{"path":"mcp/token_budget.go"}`),
		goinfertest.Says("done"))
	if _, err := h.sess.Turn(context.Background(), "read"); err != nil {
		t.Fatal(err)
	}
	if fin := h.finished("s1"); fin.Outcome != proto.OutcomeOK || fin.Calls != 3 {
		t.Fatalf("the script: %+v", fin)
	}
	if fin := h.finished("r1"); fin.Outcome != proto.OutcomeCancelled || !strings.Contains(fin.Result, "tool-call budget (4) was exceeded") {
		t.Errorf("the read after the script: %+v", fin)
	}
}

// TestAScriptStopsAtTheSessionsBudget: with the session's tool-call budget smaller than the turn's, a script stops where
// the session's does, inside the script.
func TestAScriptStopsAtTheSessionsBudget(t *testing.T) {
	b := testBudget
	b.MaxToolCalls, b.SessionToolCalls = 20, 3
	h := scriptHarness(t, b, scriptCall("s1", "for i in range(5):\n    read(path=\"mcp/token_budget.go\")\n"), goinfertest.Says("done"))
	h.sess.Turn(context.Background(), "read")
	fin := h.finished("s1")
	if fin.Outcome != proto.OutcomeError || fin.Calls != 2 || !strings.Contains(fin.Result, "budget is spent") || h.sess.calls != 3 {
		t.Fatalf("tool.finished %+v, session calls %d", fin, h.sess.calls)
	}
}

// TestAScriptsInnerResultsAreRedacted: a credential an inner call read is redacted before the script sees it, so it
// reaches neither the stored outputs nor, rearranged by the script, the model; the call records the redaction.
func TestAScriptsInnerResultsAreRedacted(t *testing.T) {
	h := scriptHarness(t, Budget{}, scriptCall("s1", "print(read(path=\"cfg.txt\")[::-1])\n"), goinfertest.Says("done"))
	if err := os.WriteFile(filepath.Join(h.ws.Root(), "cfg.txt"), []byte("key=AKIAIOSFODNN7EXAMPLE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sess.Turn(context.Background(), "read cfg"); err != nil {
		t.Fatal(err)
	}
	fin := h.finished("s1")
	out := storedOutputs(t, h, fin)
	if strings.Contains(out, "AKIAIOSFODNN7EXAMPLE") || strings.Contains(fin.Result, "ELPMAXE7NNDOFSOIAIKA") || len(fin.Redacted) == 0 {
		t.Errorf("redacted %v; result %q; stored outputs:\n%s", fin.Redacted, fin.Result, out)
	}
}

// TestAScriptThroughTheLoopCannotReadADeniedPath: through the loop's InnerCall, the read deny-list holds inside a script:
// .env is refused, and its content reaches neither the model nor the stored outputs.
func TestAScriptThroughTheLoopCannotReadADeniedPath(t *testing.T) {
	h := scriptHarness(t, Budget{}, scriptCall("s1", "print(read(path=\".env\"))\n"), goinfertest.Says("done"))
	if err := os.WriteFile(filepath.Join(h.ws.Root(), ".env"), []byte("TOKEN=hunter2-secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sess.Turn(context.Background(), "read .env"); err != nil {
		t.Fatal(err)
	}
	fin := h.finished("s1")
	out := storedOutputs(t, h, fin)
	if !strings.Contains(fin.Result, "secrets deny-list") || strings.Contains(fin.Result, "hunter2-secret") || strings.Contains(out, "hunter2-secret") {
		t.Errorf("result %q; stored outputs:\n%s", fin.Result, out)
	}
}

// leakySearcher fails with a message holding a credential.
type leakySearcher struct{}

func (leakySearcher) Search(context.Context, string, int) ([]tools.Hit, error) {
	return nil, errors.New("index at key=AKIAIOSFODNN7EXAMPLE is down")
}

// TestAScriptsInnerErrorIsRedacted: an inner call's error text reaches the script redacted, as a result would.
func TestAScriptsInnerErrorIsRedacted(t *testing.T) {
	h := newHarness(t, Budget{}, scriptCall("s1", "print(search(query=\"x\")[::-1])\n"), goinfertest.Says("done"))
	h.sess.cfg.Tools = tools.New(tools.Options{CodeMode: true, Searcher: leakySearcher{}, Blobs: h.st.Blobs})
	h.sess = New(h.sess.cfg)
	if _, err := h.sess.Turn(context.Background(), "search"); err != nil {
		t.Fatal(err)
	}
	fin := h.finished("s1")
	out := storedOutputs(t, h, fin)
	if strings.Contains(fin.Result, "ELPMAXE7NNDOFSOIAIKA") || strings.Contains(out, "AKIAIOSFODNN7EXAMPLE") || len(fin.Redacted) == 0 {
		t.Errorf("redacted %v; result %q; outputs %q", fin.Redacted, fin.Result, out)
	}
}

// TestAScriptsResultStaysWithinTheCap: the note naming the stored outputs is reserved from the cut, so the result ends
// with it and stays within the cap.
func TestAScriptsResultStaysWithinTheCap(t *testing.T) {
	h := scriptHarness(t, Budget{}, scriptCall("s1", "a = read(path=\"mcp/token_budget.go\")\nfor i in range(200):\n    print(\"line\", i, \"of the long output\")\n"), goinfertest.Says("done"))
	h.sess.cfg.MaxResultBytes = 400
	h.sess = New(h.sess.cfg)
	if _, err := h.sess.Turn(context.Background(), "print a lot"); err != nil {
		t.Fatal(err)
	}
	fin := h.finished("s1")
	storedOutputs(t, h, fin)
	// The cut's own marker is outside the cap, as for any result; the head, the tail and the note are within it.
	marker := regexp.MustCompile(`\n\[… \d+ bytes omitted[^\]]*…\]\n`).FindString(fin.Result)
	if n := len(fin.Result) - len(marker); n > 400 {
		t.Errorf("%d bytes besides the cut marker, over the 400-byte cap", n)
	}
}

// TestAScriptStopsPartwayAtTheTurnsBudget: with 3 tool calls in the turn, a script of 5 reads runs 2 (3 with itself)
// and stops there, inside the script, at the turn's own count.
func TestAScriptStopsPartwayAtTheTurnsBudget(t *testing.T) {
	b := testBudget
	b.MaxToolCalls = 3
	h := scriptHarness(t, b, scriptCall("s1", "for i in range(5):\n    read(path=\"mcp/token_budget.go\")\n"), goinfertest.Says("done"))
	if _, err := h.sess.Turn(context.Background(), "read"); err != nil {
		t.Fatal(err)
	}
	if fin := h.finished("s1"); fin.Outcome != proto.OutcomeError || fin.Calls != 2 || !strings.Contains(fin.Result, "budget is spent") {
		t.Fatalf("tool.finished %+v", fin)
	}
}

// TestAScriptsOutputsThatCannotBeStoredEndNothing: when the blob store refuses the outputs, the call's result stands
// with a note saying so, and the turn goes on.
func TestAScriptsOutputsThatCannotBeStoredEndNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through a read-only directory, so the store cannot be made to fail this way")
	}
	h := scriptHarness(t, Budget{}, scriptCall("s1", "print(len(read(path=\"mcp/token_budget.go\")))\n"), goinfertest.Says("done"))
	blobs := filepath.Join(h.st.Root(), "blobs")
	if err := os.Chmod(blobs, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(blobs, 0o700) })
	stop, err := h.sess.Turn(context.Background(), "read")
	if err != nil || stop != proto.StopEndTurn {
		t.Fatalf("stop %q, %v", stop, err)
	}
	fin := h.finished("s1")
	if fin.Outcome != proto.OutcomeOK || !strings.HasSuffix(fin.Result, "their outputs could not be stored]") || strings.Contains(fin.Result, h.st.Root()) {
		t.Errorf("tool.finished %+v", fin)
	}
	logged := false
	for _, p := range h.payloads(proto.EvError) {
		if e := p.(proto.ErrorEvent); e.Class == proto.ErrorClassStore && strings.Contains(e.Message, "not stored") && strings.Contains(e.Message, blobs) {
			logged = true
		}
	}
	if !logged {
		t.Error("the store's error, with its path, is not in the log")
	}
}

// TestAScriptsResultStaysWithinFitWindowsRoom: with fit_window on and a small window, what a script prints is cut to the
// room, and its note is reserved from it.
func TestAScriptsResultStaysWithinFitWindowsRoom(t *testing.T) {
	h := scriptHarness(t, Budget{}, scriptCall("s1", "a = read(path=\"mcp/token_budget.go\")\nfor i in range(400):\n    print(\"line\", i, \"of the long output\")\n"), goinfertest.Says("done"))
	h.sess.cfg.FitWindow = true
	h.sess = New(h.sess.cfg)
	h.script.Window = 1300 // prompt 100, reply 20, max_tokens 256 and the 512 margin leave 412 tokens: at most 2,472 bytes
	if _, err := h.sess.Turn(context.Background(), "print a lot"); err != nil {
		t.Fatal(err)
	}
	fin := h.finished("s1")
	if !fin.Truncated || !strings.Contains(fin.Result, "to fit the window") {
		t.Fatalf("not cut to the window: %d bytes", len(fin.Result))
	}
	marker := regexp.MustCompile(`\n\[… cut [^\]]*…\]\n`).FindString(fin.Result)
	// The room is at most 412 tokens at fitMaxRate bytes a token: what the script printed and its note stay within it.
	if n := len(fin.Result) - len(marker); n > 412*int(fitMaxRate) {
		t.Errorf("%d bytes besides the cut marker, over the room's %d", n, 412*int(fitMaxRate))
	}
	if m := regexp.MustCompile(`read_output (with handle )?"([^"]+)"`).FindAllStringSubmatch(fin.Result, -1); len(m) == 0 {
		t.Errorf("no handle in %q", fin.Result)
	} else if _, err := h.st.Blobs.Get(m[len(m)-1][2]); err != nil {
		t.Errorf("the last handle does not open the stored outputs: %v", err)
	}
}

// TestAScriptsLongNoteKeepsItsHandleWhole: a note over half the cap loses its prose first and keeps the read_output
// handle whole, so the stored outputs stay reachable; when even that does not fit, the whole note goes. Either way the
// result, its cut marker aside, stays within the cap.
func TestAScriptsLongNoteKeepsItsHandleWhole(t *testing.T) {
	handleRe := regexp.MustCompile(`\[tack: outputs: read_output "([^"]+)"\]$`)
	for _, c := range []struct {
		cap        int
		wantHandle bool
	}{
		{220, true},  // the full note (about 125 bytes) is over half; the short one (about 100) fits
		{100, false}, // neither fits in half
	} {
		h := scriptHarness(t, Budget{}, scriptCall("s1", "a = read(path=\"mcp/token_budget.go\")\nfor i in range(100):\n    print(\"line\", i)\n"), goinfertest.Says("done"))
		h.sess.cfg.MaxResultBytes = c.cap
		h.sess = New(h.sess.cfg)
		if _, err := h.sess.Turn(context.Background(), "print"); err != nil {
			t.Fatal(err)
		}
		fin := h.finished("s1")
		marker := regexp.MustCompile(`\n\[… \d+ bytes omitted[^\]]*…\]\n`).FindString(fin.Result)
		if n := len(fin.Result) - len(marker); n > c.cap {
			t.Errorf("cap %d: %d bytes besides the marker", c.cap, n)
		}
		m := handleRe.FindStringSubmatch(fin.Result)
		switch {
		case c.wantHandle && m == nil:
			t.Errorf("cap %d: no whole handle in %q", c.cap, fin.Result)
		case c.wantHandle:
			if _, err := h.st.Blobs.Get(m[1]); err != nil {
				t.Errorf("cap %d: the handle does not open the stored outputs: %v", c.cap, err)
			}
		case strings.Contains(fin.Result, "[tack: "):
			t.Errorf("cap %d: a cut note in %q", c.cap, fin.Result)
		default: // the note was dropped: the log says where the outputs went
			logged := false
			for _, p := range h.payloads(proto.EvError) {
				if e := p.(proto.ErrorEvent); e.Class == proto.ErrorClassStore && strings.Contains(e.Message, "no room to name them") {
					logged = true
				}
			}
			if !logged {
				t.Errorf("cap %d: the note was dropped and the log does not say where the outputs are", c.cap)
			}
		}
	}
}

// TestAScriptWithoutReadOutputOmitsTheHandleHint: when read_output is not in the session's tool set, run_script's note
// does not tell the model to call read_output.
func TestAScriptWithoutReadOutputOmitsTheHandleHint(t *testing.T) {
	h := newHarness(t, Budget{},
		scriptCall("s1", "a = read(path=\"mcp/token_budget.go\")\nprint(\"ok\")\n"),
		goinfertest.Says("done"))
	h.sess.cfg.Tools = tools.New(tools.Options{CodeMode: true})
	h.sess = New(h.sess.cfg)
	if _, err := h.sess.Turn(context.Background(), "check"); err != nil {
		t.Fatal(err)
	}
	fin := h.finished("s1")
	if strings.Contains(fin.Result, "read_output") {
		t.Errorf("without read_output in Tools, run_script result mentioned read_output: %q", fin.Result)
	}
}
