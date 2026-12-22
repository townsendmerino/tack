package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/proc"
	"github.com/townsendmerino/tack/internal/server/goinfer"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/tools/gate"
)

func TestParseFitBudgetMiB(t *testing.T) {
	for _, tc := range []struct {
		line string
		want float64
	}{
		{"fit: 16384-token cap needs 0.9 GB KV (weights 4.4 GB, budget 9.1 GB, free 12.0 GB)", 9.1 * 1024},
		{"fit: 8192-token cap needs 0.4 GiB KV (budget 6.5 GiB)", 6.5 * 1024},
		{"fit: budget 4096 MiB", 4096},
		{"fit: 32768-token cap needs 1.8 GB KV", 0},
		{"", 0},
	} {
		if got := parseFitBudgetMiB(tc.line); got != tc.want {
			t.Errorf("parseFitBudgetMiB(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

func TestRunSoakPassAndJSONL(t *testing.T) {
	replies := make([]goinfertest.Reply, 6)
	for i := range replies {
		replies[i] = goinfertest.Says("sync.Mutex guards the ring buffer cleanly.")
	}
	script := goinfertest.NewScripted("qwen-local", 16384, replies...)
	ts := httptest.NewServer(script)
	defer ts.Close()

	srv := goinfer.New("soak", ts.URL, "", ts.Client())
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	p := probes{
		now: func() time.Time {
			now = now.Add(50 * time.Millisecond)
			return now
		},
		footprint: func(pid int) (proc.Usage, error) {
			return proc.Usage{
				PhysFootprint: 4000 * bytesPerMiB,
				LifetimeMax:   4100 * bytesPerMiB,
				DiskReadBytes: 100 * bytesPerMiB,
			}, nil
		},
		memPressure: func() (models.Pressure, error) { return models.PressureNormal, nil },
		thermal:     func() (models.Thermal, error) { return models.ThermalNominal, nil },
	}
	jsonlPath := filepath.Join(t.TempDir(), "soak.jsonl")
	cfg := soakConfig{
		model:           "qwen-local",
		turns:           6,
		burstEvery:      3,
		burstChars:      2048,
		maxTokens:       64,
		turnTimeout:     10 * time.Second,
		pid:             4242,
		maxFootprintMiB: 5000,
		maxDiskReadMiB:  256,
		maxDriftPct:     20,
		jsonlPath:       jsonlPath,
	}
	var logBuf bytes.Buffer
	samples, err := runSoak(context.Background(), srv, cfg, p, &logBuf)
	if err != nil {
		t.Fatalf("runSoak: %v", err)
	}
	if len(samples) != 6 {
		t.Fatalf("got %d samples, want 6", len(samples))
	}
	if !samples[2].Burst || !samples[5].Burst || samples[0].Burst {
		t.Fatalf("burst cadence wrong: turns 1,3,6 = %v,%v,%v", samples[0].Burst, samples[2].Burst, samples[5].Burst)
	}

	var out bytes.Buffer
	rep := gate.Print(&out, "macsoak", evaluate(samples, cfg))
	if rep.Outcome != gate.OK || rep.Exit != 0 {
		t.Fatalf("expected PASS, got:\n%s", out.String())
	}

	raw, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatalf("read jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 6 {
		t.Fatalf("jsonl lines = %d, want 6", len(lines))
	}
	var s0 sample
	if err := json.Unmarshal([]byte(lines[0]), &s0); err != nil {
		t.Fatalf("unmarshal jsonl[0]: %v", err)
	}
	if s0.Turn != 1 || s0.MemoryPressure != "normal" || s0.Thermal != "nominal" || !s0.HasFootprint {
		t.Fatalf("jsonl[0] = %+v", s0)
	}
}

func TestEvaluateCatchesG4Violations(t *testing.T) {
	base := []sample{
		{Turn: 1, DecodeTPS: 40, HasFootprint: true, PhysMiB: 4000, LifetimeMaxMiB: 4000, DiskReadBytes: 100 * bytesPerMiB, memLevel: models.PressureNormal, thermalLevel: models.ThermalNominal},
		{Turn: 2, DecodeTPS: 40, HasFootprint: true, PhysMiB: 4000, LifetimeMaxMiB: 4000, DiskReadBytes: 100 * bytesPerMiB, memLevel: models.PressureNormal, thermalLevel: models.ThermalNominal},
		{Turn: 3, DecodeTPS: 40, HasFootprint: true, PhysMiB: 4000, LifetimeMaxMiB: 4000, DiskReadBytes: 100 * bytesPerMiB, memLevel: models.PressureNormal, thermalLevel: models.ThermalNominal},
		{Turn: 4, DecodeTPS: 39, HasFootprint: true, PhysMiB: 4000, LifetimeMaxMiB: 4000, DiskReadBytes: 100 * bytesPerMiB, memLevel: models.PressureNormal, thermalLevel: models.ThermalNominal},
		{Turn: 5, DecodeTPS: 39, HasFootprint: true, PhysMiB: 4000, LifetimeMaxMiB: 4000, DiskReadBytes: 100 * bytesPerMiB, memLevel: models.PressureNormal, thermalLevel: models.ThermalNominal},
		{Turn: 6, DecodeTPS: 39, HasFootprint: true, PhysMiB: 4000, LifetimeMaxMiB: 4000, DiskReadBytes: 100 * bytesPerMiB, memLevel: models.PressureNormal, thermalLevel: models.ThermalNominal},
	}
	cfg := soakConfig{maxFootprintMiB: 4500, maxDiskReadMiB: 128, maxDriftPct: 20}

	cellByName := func(cells []gate.Cell, name string) gate.Cell {
		for _, c := range cells {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("cell %q not found", name)
		return gate.Cell{}
	}

	if rep := gate.Reconcile(evaluate(base, cfg)); rep.Outcome != gate.OK {
		t.Fatalf("baseline should pass, got %+v", rep)
	}

	// Memory pressure warning fails G4.
	memBad := append([]sample(nil), base...)
	memBad[4].memLevel = models.PressureWarning
	if c := cellByName(evaluate(memBad, cfg), "memory-pressure"); c.Outcome != gate.Fail {
		t.Errorf("memory-pressure = %v, want FAIL", c.Outcome)
	}

	// Footprint exceeding plan ceiling fails G4.
	fpBad := append([]sample(nil), base...)
	fpBad[3].PhysMiB = 4800
	if c := cellByName(evaluate(fpBad, cfg), "footprint"); c.Outcome != gate.Fail {
		t.Errorf("footprint = %v, want FAIL", c.Outcome)
	}

	// Silent mmap thrashing (post-warmup disk reads > ceiling) fails G4.
	diskBad := append([]sample(nil), base...)
	diskBad[5].DiskReadBytes = 500 * bytesPerMiB
	if c := cellByName(evaluate(diskBad, cfg), "disk-thrash"); c.Outcome != gate.Fail {
		t.Errorf("disk-thrash = %v, want FAIL", c.Outcome)
	}

	// Throughput drift > 20% fails G4.
	driftBad := append([]sample(nil), base...)
	driftBad[3].DecodeTPS, driftBad[4].DecodeTPS, driftBad[5].DecodeTPS = 25, 24, 23
	if c := cellByName(evaluate(driftBad, cfg), "throughput-drift"); c.Outcome != gate.Fail {
		t.Errorf("throughput-drift = %v, want FAIL", c.Outcome)
	}

	// Thermal trapping fails thermal cell.
	thBad := append([]sample(nil), base...)
	thBad[5].thermalLevel = models.ThermalTrapping
	if c := cellByName(evaluate(thBad, cfg), "thermal"); c.Outcome != gate.Fail {
		t.Errorf("thermal = %v, want FAIL", c.Outcome)
	}
}

func TestRunSoakStopsImmediatelyOnCriticalMemoryPressure(t *testing.T) {
	script := goinfertest.NewScripted("m", 16384, goinfertest.Says("one"), goinfertest.Says("two"), goinfertest.Says("three"))
	ts := httptest.NewServer(script)
	defer ts.Close()

	srv := goinfer.New("soak", ts.URL, "", ts.Client())
	var calls atomic.Int32
	p := probes{
		now:       time.Now,
		footprint: func(int) (proc.Usage, error) { return proc.Usage{}, proc.ErrFootprintUnsupported },
		memPressure: func() (models.Pressure, error) {
			if calls.Add(1) >= 2 {
				return models.PressureCritical, nil
			}
			return models.PressureNormal, nil
		},
		thermal: func() (models.Thermal, error) { return models.ThermalNominal, nil },
	}
	samples, err := runSoak(context.Background(), srv, soakConfig{
		model:       "m",
		turns:       5,
		maxTokens:   32,
		turnTimeout: 10 * time.Second,
	}, p, nil)
	if err != nil {
		t.Fatalf("runSoak: %v", err)
	}
	if len(samples) != 1 {
		t.Fatalf("got %d turns, want immediate stop after critical pressure on turn 1", len(samples))
	}
}

func TestRunCLI(t *testing.T) {
	var out, logBuf bytes.Buffer
	if code := run(nil, &out, &logBuf); code != 2 || !strings.Contains(out.String(), "VERDICT: INCONCLUSIVE") {
		t.Fatalf("no flags: code=%d out=%q", code, out.String())
	}

	script := goinfertest.NewScripted("local-m", 16384, goinfertest.Says("ok 1"), goinfertest.Says("ok 2"))
	ts := httptest.NewServer(script)
	defer ts.Close()

	out.Reset()
	logBuf.Reset()
	code := run([]string{"-url", ts.URL, "-turns", "2", "-burst-every", "0"}, &out, &logBuf)
	if code != 0 || !strings.Contains(out.String(), "VERDICT: PASS") {
		t.Fatalf("cli -url: code=%d out=\n%s\nlog=\n%s", code, out.String(), logBuf.String())
	}
}
