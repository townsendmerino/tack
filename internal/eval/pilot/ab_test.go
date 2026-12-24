package pilot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/config"
)

func TestABOrderInterleaves(t *testing.T) {
	for n, want := range map[int]string{
		3: "A1 B1 B2 A2 A3 B3",
		4: "A1 B1 B2 A2 A3 B3 B4 A4",
		7: "A1 B1 B2 A2 A3 B3 B4 A4 A5 B5 B6 A6 A7 B7",
	} {
		arms, reps := interleave([]Arm{{Name: "A"}, {Name: "B"}}, n)
		var got []string
		for i, a := range arms {
			got = append(got, fmt.Sprintf("%s%d", a.Name, reps[i]))
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%d per arm: order %v, want %s", n, got, want)
		}
	}
}

// TestTackConfigSwitchesSettingsOn: an arm's settings reach tack's own config, and every RunSettings name is a [run]
// key tack accepts (config.Load refuses an unknown key).
func TestTackConfigSwitchesSettingsOn(t *testing.T) {
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "token"), []byte("k\n"), 0o600)
	p := filepath.Join(out, "config.toml")
	var all []string
	for s := range RunSettings {
		all = append(all, s)
	}
	os.WriteFile(p, []byte(TackConfig(Server{BaseURL: "http://127.0.0.1:1", Model: "qwen"}, out, all...)), 0o600)
	c, err := config.Load(p)
	if err != nil {
		t.Fatalf("tack refuses an arm's settings %v: %v", all, err)
	}
	if r := c.Run; !r.FitWindow || !r.StopRepeats || !r.ResultNotes || !r.EditMessages || !r.NoInstructions || !r.InstructionsHead || !r.RefuseDuplicateEdits || !r.VerifyDone || !r.InjectContext || !r.RepoMap || !r.MaskObservations || r.BestOf != 3 || !r.LeanResults || !r.CompactAtCliff || !r.WidenRepeats || !r.Summarize || !r.SummaryRetrieve || !r.Interp || !r.BanFailedRepeat || !r.SalienceMask || !r.BanRepeatTool {
		t.Fatalf("an arm's settings are not all on in its config: %+v", r)
	}
	os.WriteFile(p, []byte(TackConfig(Server{BaseURL: "http://127.0.0.1:1", Model: "qwen"}, out)), 0o600)
	if c, err := config.Load(p); err != nil || c.Run.FitWindow {
		t.Fatalf("an arm with no settings: fit_window %v, %v", c.Run.FitWindow, err)
	}
	// Every arm's sandboxed commands may read ~/models and nothing else added.
	if c, err := config.Load(p); err != nil || len(c.Sandbox.Read) != 1 || c.Sandbox.Read[0] != ModelsDir() {
		t.Fatalf("an arm's [sandbox] read: %q, %v; want only %s", c.Sandbox.Read, err, ModelsDir())
	}
}

func TestRunPilotRefusesABadComparison(t *testing.T) {
	for name, o := range map[string]Options{
		"four arms":       {A1: "tack", A1Arms: []Arm{{Name: "A"}, {Name: "B"}, {Name: "C"}, {Name: "D"}}, Out: t.TempDir()},
		"reps, no arm":    {A1: "tack", A1Reps: 2, Out: t.TempDir()},
		"unknown setting": {A1: "tack", A1Arms: []Arm{{Name: "A"}, {Name: "B", Settings: []string{"fit_windw"}}}, Out: t.TempDir()},
	} {
		if err := RunPilot(context.Background(), o); err == nil {
			t.Errorf("%s: RunPilot ran", name)
		}
	}
}

// TestArmsRunWithKnowledgeOff: no arm can turn on .agents/knowledge/ (ADR-007; DESIGN §6.7, "Measured runs start with
// memory off and empty"): it is not a RunSettings name, and an arm's config with every setting on leaves it off.
func TestArmsRunWithKnowledgeOff(t *testing.T) {
	if RunSettings["knowledge"] {
		t.Fatal("knowledge is an arm setting: one run's notes could reach another")
	}
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "token"), []byte("k\n"), 0o600)
	p := filepath.Join(out, "config.toml")
	var all []string
	for s := range RunSettings {
		all = append(all, s)
	}
	os.WriteFile(p, []byte(TackConfig(Server{BaseURL: "http://127.0.0.1:1", Model: "qwen"}, out, all...)), 0o600)
	c, err := config.Load(p)
	if err != nil || c.Run.Knowledge {
		t.Fatalf("an arm's config: knowledge %v, %v", c.Run.Knowledge, err)
	}
}

// TestSectionSearchIsNotAnArmSetting: no E1 arm asks ken for instruction sections before its latency is measured.
func TestSectionSearchIsNotAnArmSetting(t *testing.T) {
	if RunSettings["section_search"] {
		t.Fatal("section_search is an arm setting")
	}
}

// TestRecentlyChangedIsNotAnArmSetting: no E1 arm adds recently_changed until a screen registers it; an arm's tool set,
// and so its fixed prompt, stays as calibrated.
func TestRecentlyChangedIsNotAnArmSetting(t *testing.T) {
	if RunSettings["recently_changed"] {
		t.Fatal("recently_changed is an arm setting")
	}
}

// TestThreeArmsInterleave: C12's three arms run A B C C B A A B C per task (calibration §18.2), each arm's runs
// numbered from 1.
func TestThreeArmsInterleave(t *testing.T) {
	arms, reps := interleave([]Arm{{Name: "A"}, {Name: "B"}, {Name: "C"}}, 3)
	var got []string
	for i, a := range arms {
		got = append(got, fmt.Sprintf("%s%d", a.Name, reps[i]))
	}
	if s := strings.Join(got, " "); s != "A1 B1 C1 C2 B2 A2 A3 B3 C3" {
		t.Errorf("three arms: %s", s)
	}
}

// TestC12SettingsAreArmSettings: summarize and summary_retrieve are arm settings, registered by C12 (calibration §18),
// and an arm with both gets both in its config.
func TestC12SettingsAreArmSettings(t *testing.T) {
	if !RunSettings["summarize"] || !RunSettings["summary_retrieve"] {
		t.Fatal("C12's settings are not arm settings")
	}
	out := t.TempDir()
	os.WriteFile(filepath.Join(out, "token"), []byte("k\n"), 0o600)
	p := filepath.Join(out, "config.toml")
	os.WriteFile(p, []byte(TackConfig(Server{BaseURL: "http://127.0.0.1:1", Model: "qwen"}, out, "summarize", "summary_retrieve")), 0o600)
	if c, err := config.Load(p); err != nil || !c.Run.Summarize || !c.Run.SummaryRetrieve {
		t.Fatalf("arm C's config: %v", err)
	}
}

// TestSubagentsIsNotAnArmSetting: no E1 arm gets the task tool until a screen registers it; an arm's tool set, and so
// its fixed prompt, stays as calibrated.
func TestSubagentsIsNotAnArmSetting(t *testing.T) {
	if RunSettings["subagents"] {
		t.Fatal("subagents is an arm setting")
	}
}
