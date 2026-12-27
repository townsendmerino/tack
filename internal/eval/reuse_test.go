package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/models"
)

func countLinesMatching(t *testing.T, path, target string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if line == target {
			n++
		}
	}
	return n
}

func TestRunResumeSkipsCompletedAndRerunsVoidOrChanged(t *testing.T) {
	t.Setenv("TACK_FAKE_GOINFER", "1")
	t.Setenv(tokenEnv, "")

	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	os.MkdirAll(ws, 0o755)
	os.WriteFile(filepath.Join(ws, "big.go"), bytes.Repeat([]byte("package big // filler code text here\n"), 3000), 0o644)

	modelA := filepath.Join(dir, "a.gguf")
	modelB := filepath.Join(dir, "b.gguf")
	modelC := filepath.Join(dir, "c.gguf")
	os.WriteFile(modelA, []byte("weights-a-v1"), 0o644)
	os.WriteFile(modelB, []byte("weights-b-v1"), 0o644)
	os.WriteFile(modelC, []byte("weights-c-v1"), 0o644)

	counts := filepath.Join(dir, "counts.txt")
	t.Setenv("TACK_FAKE_COUNT_FILE", counts)

	out := filepath.Join(dir, "out")
	lock := filepath.Join(dir, "lock")
	m := &Manifest{
		Box:          "test",
		GoinferServe: os.Args[0],
		GoinferRev:   "rev-g1",
		Workspace:    ws,
		Arms: []Arm{
			{Name: "arm-ok", ModelPath: modelA, Args: cpu, Ctx: []int{8192}},
			{Name: "arm-void", ModelPath: modelB, Args: []string{"-backend", "metal"}, Ctx: []int{8192}}, // fakeServe decodes on cpu -> void!
			{Name: "arm-changed", ModelPath: modelC, Args: cpu, Ctx: []int{4096}},                        // window < 8192 -> measured fail
		},
	}

	res1, err := Run(context.Background(), Options{
		Manifest: m, Out: out, TackRev: "tack-1", LockPath: lock,
		Pressure: func() (models.Pressure, error) { return models.PressureNormal, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res1) != 3 || res1[0].Verdict == "void" || res1[1].Verdict != "void" || res1[2].Verdict != "fail" {
		t.Fatalf("pass 1 results: %+v", res1)
	}
	if got := countLinesMatching(t, counts, "load:arm-ok"); got != 1 {
		t.Fatalf("pass 1 load:arm-ok = %d, want 1", got)
	}

	// Fix arm-void's args to match cpu, and mutate arm-changed's model file bytes so its cell_key changes.
	m.Arms[1].Args = cpu
	m.Arms[1].DecodePath = ""
	os.WriteFile(modelC, []byte("weights-c-v2-mutated"), 0o644)

	var log2 bytes.Buffer
	res2, err := Run(context.Background(), Options{
		Manifest: m, Out: out, Resume: true, TackRev: "tack-1", LockPath: lock, Log: &log2,
		Pressure: func() (models.Pressure, error) { return models.PressureNormal, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2) != 3 || res2[0].Verdict != res1[0].Verdict || res2[1].Verdict == "void" || res2[2].Verdict != "fail" {
		t.Fatalf("pass 2 results: %+v", res2)
	}
	// arm-ok must NOT have loaded again; arm-void and arm-changed must each have loaded a second time.
	if got := countLinesMatching(t, counts, "load:arm-ok"); got != 1 {
		t.Fatalf("arm-ok loaded %d times across resume, want 1 (log:\n%s)", got, log2.String())
	}
	if got := countLinesMatching(t, counts, "load:arm-void"); got != 2 {
		t.Fatalf("arm-void loaded %d times across resume, want 2", got)
	}
	if got := countLinesMatching(t, counts, "load:arm-changed"); got != 2 {
		t.Fatalf("arm-changed loaded %d times across resume, want 2", got)
	}
}

func TestRunReuseDeterministicCheckAndFit(t *testing.T) {
	t.Setenv("TACK_FAKE_GOINFER", "1")
	t.Setenv(tokenEnv, "")

	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	os.MkdirAll(ws, 0o755)
	os.WriteFile(filepath.Join(ws, "big.go"), bytes.Repeat([]byte("package big // filler code text here\n"), 3000), 0o644)

	modelA := filepath.Join(dir, "a.gguf")
	modelP := filepath.Join(dir, "p.gguf")
	os.WriteFile(modelA, []byte("weights-a"), 0o644)
	os.WriteFile(modelP, []byte("weights-p"), 0o644)

	counts := filepath.Join(dir, "counts.txt")
	t.Setenv("TACK_FAKE_COUNT_FILE", counts)

	lock := filepath.Join(dir, "lock")
	m := &Manifest{
		Box:          "test",
		GoinferServe: os.Args[0],
		GoinferRev:   "rev-g1",
		Workspace:    ws,
		Arms: []Arm{
			{Name: "arm-a", ModelPath: modelA, Args: cpu, Ctx: []int{8192}},
			{Name: "probe-p", ModelPath: modelP, Args: []string{"-backend", "cuda"}, ExpectFallback: "cpu", Ctx: []int{8192}},
		},
	}

	// 1. A fit-only run produces "admitted" for arm-a and "fallback" for probe-p.
	outFit := filepath.Join(dir, "out-fit")
	resFit, err := Run(context.Background(), Options{
		Manifest: m, Out: outFit, FitOnly: true, TackRev: "tack-1", LockPath: lock,
		Pressure: func() (models.Pressure, error) { return models.PressureNormal, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if resFit[0].Verdict != "admitted" || resFit[1].Verdict != "fallback" {
		t.Fatalf("fit-only verdicts: %+v", resFit)
	}

	// Resuming a full timed run on outFit must NOT treat "admitted" as a completed timed verdict for arm-a,
	// whereas probe-p's "fallback" verdict IS complete.
	resFull1, err := Run(context.Background(), Options{
		Manifest: m, Out: outFit, Resume: true, FitOnly: false, TackRev: "tack-1", LockPath: lock,
		Pressure: func() (models.Pressure, error) { return models.PressureNormal, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if resFull1[0].Verdict == "admitted" || resFull1[0].Verdict == "void" || resFull1[1].Verdict != "fallback" {
		t.Fatalf("full resume over fit-only: %+v", resFull1)
	}
	if got := countLinesMatching(t, counts, "check"); got != 1 {
		t.Fatalf("check count after first full run = %d, want 1", got)
	}
	if got := countLinesMatching(t, counts, "load:probe-p"); got != 1 {
		t.Fatalf("probe-p loaded %d times, want 1 (reused on resume)", got)
	}

	// 2. Now run in a brand-new output directory at a NEW TackRev ("tack-2") with ReuseFrom pointing at outFit/results.jsonl.
	// Because goinfer-serve, model, and args are unchanged, serve_key matches:
	// - arm-a MUST still load live and run smoke/ttft/decode live, but MUST reuse deterministic `goinfer-serve check` without spawning `check` again;
	// - probe-p (non-timed fit probe) MUST reuse its deterministic fallback verdict without loading again.
	outRev2 := filepath.Join(dir, "out-rev2")
	resRev2, err := Run(context.Background(), Options{
		Manifest:  m,
		Out:       outRev2,
		ReuseFrom: filepath.Join(outFit, "results.jsonl"),
		TackRev:   "tack-2",
		LockPath:  lock,
		Pressure:  func() (models.Pressure, error) { return models.PressureNormal, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if resRev2[0].Verdict != resFull1[0].Verdict || resRev2[1].Verdict != "fallback" {
		t.Fatalf("rev2 results: %+v, want %+v", resRev2, resFull1)
	}
	if got := countLinesMatching(t, counts, "check"); got != 1 {
		t.Fatalf("check spawned %d times, want 1 (deterministic check should be reused across tackRev bump)", got)
	}
	if got := countLinesMatching(t, counts, "load:arm-a"); got != 3 {
		t.Fatalf("load:arm-a = %d, want 3 (fit-only + full1 + live load in rev2)", got)
	}
	if got := countLinesMatching(t, counts, "load:probe-p"); got != 1 {
		t.Fatalf("load:probe-p = %d, want 1 (non-timed fit probe reused via serve_key)", got)
	}
	if b, err := os.ReadFile(filepath.Join(outRev2, "check-arm-a.txt")); err != nil || !strings.Contains(string(b), "all 1 checks passed") {
		t.Fatalf("copied check-arm-a.txt missing or wrong: %v %q", err, b)
	}

	// Verify outRev2/results.jsonl carries cell_key, serve_key, live ttft/decode, and reused check.
	raw, err := os.ReadFile(filepath.Join(outRev2, "results.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	sawReusedCheck, sawLiveDecode := false, false
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec["cell_key"] == "" || rec["serve_key"] == "" {
			t.Fatalf("record missing cell_key or serve_key: %s", line)
		}
		if rec["arm"] == "arm-a" && rec["phase"] == "check" && rec["reused"] == true {
			sawReusedCheck = true
		}
		if rec["arm"] == "arm-a" && rec["phase"] == "decode_summary" {
			sawLiveDecode = true
		}
	}
	if !sawReusedCheck || !sawLiveDecode {
		t.Fatalf("sawReusedCheck=%v sawLiveDecode=%v in:\n%s", sawReusedCheck, sawLiveDecode, raw)
	}
}
