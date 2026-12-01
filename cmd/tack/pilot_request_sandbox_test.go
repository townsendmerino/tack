//go:build darwin && sandboxtest

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestPilotArmsSendTheirRecordedFirstRequest: an A1 run, made as the pilot makes it (pilot.TackConfig's config and
// RunTack's own command line: --edit, --preflight, --instructions whole), sends the model the same first request byte
// for byte as testdata/pilot-first-request-<arm>.json. Those files were recorded on main at b42d4d3, before named
// profiles, from a detached checkout of that commit with only this test added and pilot.tackConfig renamed TackConfig.
// Never run -update on a branch that changes what it checks: that records the change as the baseline. Re-record only
// from a main commit, and say which in the commit that adopts the files. Two arms: none (A1 as registered, the whole
// instruction file) and §12.25's B (the bundle, the file's head). Paths that differ per run are replaced by
// placeholders.
func TestPilotArmsSendTheirRecordedFirstRequest(t *testing.T) {
	arms := map[string][]string{
		"none":     nil,
		"bundle-b": {"fit_window", "stop_repeats", "result_notes", "instructions_head", "refuse_duplicate_edits", "verify_done", "edit_tolerances"},
	}
	for arm, settings := range arms {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		ws := filepath.Join(root, "w") // the request names the repository by its base name: fixed, not t.TempDir's counter
		if err := os.Mkdir(ws, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{
			"go.mod":    "module example.com/w\n\ngo 1.22\n",
			"w.go":      "package w\n\nfunc Add(a, b int) int { return a - b }\n",
			"CLAUDE.md": "# notes\n\n## Rules\n\nStage explicit paths.\n\n## Tests\n\nRun the canary.\n",
		} {
			if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		script := goinfertest.NewScripted("m", 16384, goinfertest.Calls("", "d", "done", `{"reason":"x"}`),
			goinfertest.Calls("", "d2", "done", `{"reason":"x"}`), goinfertest.Calls("", "d3", "done", `{"reason":"x"}`),
			goinfertest.Calls("", "d4", "done", `{"reason":"x"}`), goinfertest.Calls("", "d5", "done", `{"reason":"x"}`))
		ts := httptest.NewServer(script)
		own, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg := filepath.Join(own, "config.toml")
		if err := os.WriteFile(filepath.Join(own, "token"), []byte("k\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfg, []byte(pilot.TackConfig(pilot.Server{BaseURL: ts.URL, Model: "m"}, own, settings...)), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		dispatch([]string{"run", "--config", cfg, "--workspace", ws, "--edit", "--preflight", pilot.PreflightCommand,
			"--instructions", "whole", "--json", "Make Add add."}, &stdout, &stderr)
		ts.Close()
		if len(script.Requests) == 0 {
			t.Fatalf("%s: no request; stderr: %s", arm, stderr.String())
		}
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, script.Requests[0], "", "  "); err != nil {
			t.Fatal(err)
		}
		got := strings.NewReplacer(ws, "<WS>", own, "<OWN>", ts.URL, "<URL>").Replace(pretty.String()) + "\n"
		golden := filepath.Join("testdata", "pilot-first-request-"+arm+".json")
		if *update {
			if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s: the first request differs from %s:\n%s", arm, golden, got)
		}
	}
}

// TestPilotArmEditsKeepTheirTolerances: in an A1 run made as the pilot makes it, every edit is allowed by the mode (auto,
// no question), so edit_tolerances, which applies only then (tools.editTool.tolerate), still moves an edit as it did
// when the arms were measured. §12.25's B alone and with best_of_3: each attempt is a session of the same core in auto
// mode. The edit's permission.resolved says "mode", and its old_string, which matches only with whitespace ignored,
// applies. (Subagents, not an arm setting, are plan-mode children with no edit tool.)
func TestPilotArmEditsKeepTheirTolerances(t *testing.T) {
	bundle := []string{"fit_window", "stop_repeats", "result_notes", "instructions_head", "refuse_duplicate_edits", "verify_done", "edit_tolerances"}
	for name, settings := range map[string][]string{"bundle-b": bundle, "bundle-b best_of_3": append(slices.Clone(bundle), "best_of_3")} {
		ws := gitRepoWith(t, map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n", "w.go": "package w\n\nfunc Add(a, b int) int { return a - b }\n"})
		script := goinfertest.NewScripted("m", 16384,
			goinfertest.Calls("", "r1", "read", `{"path":"w.go"}`),
			goinfertest.Calls("", "e1", "edit", `{"path":"w.go","old_string":"return a-b","new_string":"return a + b"}`),
			goinfertest.Calls("", "b1", "bash", `{"command":"go build ./..."}`),
			goinfertest.Calls("", "d1", "done", `{"reason":"Add adds"}`))
		ts := httptest.NewServer(script)
		own, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cfg := filepath.Join(own, "config.toml")
		if err := errors.Join(os.WriteFile(filepath.Join(own, "token"), []byte("k\n"), 0o600),
			os.WriteFile(cfg, []byte(pilot.TackConfig(pilot.Server{BaseURL: ts.URL, Model: "m"}, own, settings...)), 0o600)); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := dispatch([]string{"run", "--config", cfg, "--workspace", ws, "--edit", "--preflight", pilot.PreflightCommand,
			"--instructions", "whole", "--json", "Make Add add."}, &stdout, &stderr)
		ts.Close()
		got, err := os.ReadFile(filepath.Join(ws, "w.go"))
		if err != nil {
			t.Fatal(err)
		}
		if code != exitOK || !strings.Contains(string(got), "return a + b") {
			t.Fatalf("%s: exit %d, w.go %q\nstderr: %s", name, code, got, stderr.String())
		}
		var resolvedBy, result string
		for line := range strings.SplitSeq(stdout.String(), "\n") {
			var ev struct {
				Type    string `json:"type"`
				Payload struct {
					ID     string `json:"id"`
					By     string `json:"by"`
					Result string `json:"result"`
				} `json:"payload"`
			}
			if json.Unmarshal([]byte(line), &ev) != nil || ev.Payload.ID != "e1" {
				continue
			}
			switch ev.Type {
			case "permission.resolved":
				resolvedBy = ev.Payload.By
			case "tool.finished":
				result = ev.Payload.Result
			}
		}
		if resolvedBy != "mode" || !strings.Contains(result, "(old_string matched with") {
			t.Errorf("%s: the edit was allowed by %q with result %q; want by mode, tolerated", name, resolvedBy, result)
		}
	}
}

// gitRepoWith is a git repository holding files, committed, under a fixed directory name.
func gitRepoWith(t *testing.T, files map[string]string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "w")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	for _, args := range [][]string{{"init", "-q"}, append([]string{"add"}, names...), {"commit", "-q", "-m", "base"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return ws
}

// TestPilotC18ArmEndsItsSystemPromptWithTheHint: C18's B (calibration pre-registration §24), run as the pilot runs it,
// sends a first request whose system prompt ends with loop.CodeModeHint, after everything else the run puts there.
func TestPilotC18ArmEndsItsSystemPromptWithTheHint(t *testing.T) {
	settings := []string{"fit_window", "stop_repeats", "result_notes", "instructions_head", "refuse_duplicate_edits", "verify_done",
		"edit_tolerances", "code_mode", "code_mode_hint"}
	ws := gitRepoWith(t, map[string]string{"go.mod": "module example.com/w\n\ngo 1.22\n", "w.go": "package w\n",
		"CLAUDE.md": "# notes\n\n## Rules\n\nStage explicit paths.\n"})
	script := goinfertest.NewScripted("m", 16384, goinfertest.Calls("", "d", "done", `{"reason":"x"}`),
		goinfertest.Calls("", "d2", "done", `{"reason":"x"}`))
	ts := httptest.NewServer(script)
	own, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(own, "config.toml")
	if err := errors.Join(os.WriteFile(filepath.Join(own, "token"), []byte("k\n"), 0o600),
		os.WriteFile(cfg, []byte(pilot.TackConfig(pilot.Server{BaseURL: ts.URL, Model: "m"}, own, settings...)), 0o600)); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	dispatch([]string{"run", "--config", cfg, "--workspace", ws, "--edit", "--preflight", pilot.PreflightCommand,
		"--instructions", "whole", "--json", "Make it."}, &stdout, &stderr)
	ts.Close()
	if len(script.Requests) == 0 {
		t.Fatalf("no request; stderr: %s", stderr.String())
	}
	var req struct {
		System string `json:"system"`
	}
	if err := json.Unmarshal(script.Requests[0], &req); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(req.System, "\n"+loop.CodeModeHint) {
		t.Errorf("the system prompt does not end with the hint:\n%s", req.System)
	}
}
