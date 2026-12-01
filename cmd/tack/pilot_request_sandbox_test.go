//go:build darwin && sandboxtest

package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestPilotArmsSendTheirRecordedFirstRequest: an A1 run, made as the pilot makes it (pilot.TackConfig's config and
// RunTack's own command line: --edit, --preflight, --instructions whole), sends the model the same first request byte
// for byte as testdata/pilot-first-request-<arm>.json, which was recorded on main before named profiles
// (-update rewrites it). Two arms: none (A1 as registered, the whole instruction file) and
// §12.25's B (the bundle, the file's head). Paths that differ per run are replaced by placeholders.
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
