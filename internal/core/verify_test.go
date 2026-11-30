package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestVerifyCommandsThroughTheCore: the owner's declared verification commands for a workspace (Options.VerifyCommands)
// reach its session: done after an edit asks for the first of them, a bash call running one goes through the shell as
// any call does and counts, and done is then accepted. A session in another workspace gets none: the same call does not
// count, and done is refused with Go's advice.
func TestVerifyCommandsThroughTheCore(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "just"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws := gitWorkspace(t, "")
	for _, declared := range []bool{true, false} {
		var ran, asked []string
		evs, _ := editTurn(t, ws, func(o *Options) {
			o.VerifyDone = true
			o.VerifyCommands = func(root string) []string {
				asked = append(asked, root)
				if declared {
					return []string{"nosuch-tool check", "just verify"}
				}
				return nil
			}
			o.Edit = func(root string, _ sandbox.Target) (EditKit, error) {
				return EditKit{Shell: scriptShell{out: "ok\n", ran: &ran}, Engine: &perms.Engine{Root: root, Sandboxed: true,
					Path: bin + string(os.PathListSeparator) + os.Getenv("PATH")}}, nil
			}
		}, goinfertest.Calls("", "r", "read", readA), goinfertest.Calls("", "e", "edit", edit1),
			goinfertest.Calls("", "d1", "done", doneIn), goinfertest.Calls("", "b", "bash", `{"command":"just verify unit"}`),
			goinfertest.Calls("", "d2", "done", doneIn), goinfertest.Calls("", "d3", "done", doneIn),
			goinfertest.Calls("", "d4", "done", doneIn), goinfertest.Calls("", "d5", "done", doneIn))
		res := toolResults(evs)
		if len(asked) != 1 || !slices.Equal(ran, []string{"just verify unit"}) {
			t.Fatalf("declared %v: asked for %q; ran %q", declared, asked, ran)
		}
		if declared {
			if want := loop.VerifyRefusal + " your change at call 2. The declared verification command nosuch-tool check names no program tack finds here, so it cannot count.\nRun just verify, this workspace's verification command, then call done."; res["d1"] != want {
				t.Errorf("refusal %q, want %q", res["d1"], want)
			}
			if res["d2"] != "done" {
				t.Errorf("after just verify: done %q", res["d2"])
			}
			if n := notices(evs); len(n) != 1 || !strings.Contains(n[0], `"nosuch-tool check"`) {
				t.Errorf("notices %q", n)
			}
			continue
		}
		if !strings.HasSuffix(res["d1"], loop.VerifyAdvice) || !strings.HasPrefix(res["d2"], loop.VerifyRefusal) {
			t.Errorf("undeclared: done %q, then %q", res["d1"], res["d2"])
		}
	}
}
