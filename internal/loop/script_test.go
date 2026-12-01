package loop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/tools"
)

// scriptHarness is newHarness with code mode, its script's calls limited by the turn's budget as core sets them.
func scriptHarness(t *testing.T, b Budget, replies ...goinfertest.Reply) *harness {
	t.Helper()
	h := newHarness(t, b, replies...)
	h.sess.cfg.Tools = tools.New(tools.Options{CodeMode: true, Blobs: h.st.Blobs, ScriptCalls: func(ctx context.Context) (int, bool) {
		r, ok := RemainingFrom(ctx)
		return r.ToolCalls, ok
	}})
	h.sess = New(h.sess.cfg)
	return h
}

func scriptCall(id, script string) goinfertest.Reply {
	in, _ := json.Marshal(map[string]string{"script": script})
	return goinfertest.Calls("", id, tools.ScriptTool, string(in))
}

var handleRe = regexp.MustCompile(`read_output with handle "([^"]+)"`)

// TestAScriptCallThroughTheLoop: the model sees only what the script printed and a note naming the stored outputs; the
// stored outputs hold every call's whole result; the call records its inner calls; and the log rebuilds the request.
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
	next := string(h.script.Requests[1])
	if strings.Contains(next, "func applyTokenBudget() {}") {
		t.Error("the whole read reached the model")
	}
	m := handleRe.FindStringSubmatch(fin.Result)
	if m == nil {
		t.Fatalf("no handle in %q", fin.Result)
	}
	blob, err := h.st.Blobs.Get(m[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"### read ", "func applyTokenBudget() {}", "### grep ", "### glob "} {
		if !strings.Contains(string(blob), want) {
			t.Errorf("the stored outputs lack %q", want)
		}
	}
	h.checkRebuild(t)
}

// TestAScriptsCallsCountTowardTheTurn: the turn's tool-call budget counts the calls inside a script, and a script stops
// where the budget does.
func TestAScriptsCallsCountTowardTheTurn(t *testing.T) {
	b := testBudget
	b.MaxToolCalls = 3
	h := scriptHarness(t, b,
		scriptCall("s1", "for i in range(5):\n    read(path=\"mcp/token_budget.go\")\nprint(\"all read\")\n"),
		goinfertest.Says("done"))
	h.sess.Turn(context.Background(), "read it five times")
	fin := h.finished("s1")
	if fin.Outcome != proto.OutcomeError || fin.Calls != 2 || !strings.Contains(fin.Result, "budget is spent") {
		t.Fatalf("tool.finished %+v", fin)
	}
}

// TestAScriptsStoredOutputsAreRedacted: a credential an inner call read never reaches the blob store, and the call
// records that it was redacted.
func TestAScriptsStoredOutputsAreRedacted(t *testing.T) {
	h := scriptHarness(t, Budget{}, scriptCall("s1", "read(path=\"cfg.txt\")\nprint(\"ok\")\n"), goinfertest.Says("done"))
	os.WriteFile(filepath.Join(h.ws.Root(), "cfg.txt"), []byte("key=AKIAIOSFODNN7EXAMPLE\n"), 0o644)
	if _, err := h.sess.Turn(context.Background(), "read cfg"); err != nil {
		t.Fatal(err)
	}
	fin := h.finished("s1")
	m := handleRe.FindStringSubmatch(fin.Result)
	if m == nil {
		t.Fatalf("no handle in %q", fin.Result)
	}
	blob, _ := h.st.Blobs.Get(m[1])
	if strings.Contains(string(blob), "AKIAIOSFODNN7EXAMPLE") || len(fin.Redacted) == 0 {
		t.Errorf("redacted %v; the stored outputs:\n%s", fin.Redacted, blob)
	}
}
