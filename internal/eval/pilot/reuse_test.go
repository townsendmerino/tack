package pilot

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func readPilotRecords(t *testing.T, out string) []Record {
	t.Helper()
	f, err := os.Open(filepath.Join(out, "results.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var recs []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return recs
}

// TestRunPilotResumePairedTaskBoundary verifies that resuming an interrupted paired job (Screen / ABBA):
//  1. skips tasks whose full interleaved block already completed with matching CellKeys;
//  2. voids an orphaned partial run of an interrupted task and re-runs that task's whole paired block in the new
//     session (never pairing pre-crash arm A with post-restart arm B);
//  3. voids and re-runs a completed task whole when an input bound into CellKey (such as arm Settings) changes.
func TestRunPilotResumePairedTaskBoundary(t *testing.T) {
	t.Setenv("GOFLAGS", "")
	f := newFixture(t)
	mirrors := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", "--mirror", f.src, filepath.Join(mirrors, "m.git")).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	t.Setenv("TACK_FAKE_OPENCODE", "ok")
	t.Setenv("TACK_FAKE_TACK", "1")
	t.Setenv("TACK_FAKE_OPENCODE_FIX", f.fixedSrc)
	t.Setenv("TACK_FAKE_OPENCODE_FIX_DEST", "calc/calc.go")
	t.Setenv("TACK_FAKE_OPENCODE_FIX_ARM_HAS_MCP", "false")

	out := t.TempDir()
	serveLog := filepath.Join(out, "serve.log")
	os.WriteFile(serveLog, nil, 0o644)

	t1, t2 := f.task, f.task
	t1.N, t2.N = 1, 2

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	cellCalls := 0
	baseOpts := func(ctxCancel func(), cells *int, settings []string, resume bool) Options {
		return Options{
			Tasks:          []Task{t1, t2},
			Mirrors:        mirrors,
			Opencode:       os.Args[0],
			A1:             os.Args[0],
			Screen:         true,
			A0:             Arm{Name: "A0"},
			A1Arms:         []Arm{{Name: "A1", Settings: settings}},
			Resume:         resume,
			TackRev:        "rev-1",
			ServerIdentity: "serve-v1|model-v1",
			Cell: func(context.Context) (string, string) {
				*cells++
				if ctxCancel != nil && *cells == 4 {
					// Cancel right after task 2's first arm (run #3) finished, before task 2's second arm (run #4) starts.
					ctxCancel()
				}
				return "clean", ""
			},
			Server:   Server{BaseURL: "http://x", Model: "qwen", Context: 16384},
			ServeLog: serveLog,
			Out:      out,
			MinFree:  1,
			Cap:      time.Minute,
			Log:      io.Discard,
		}
	}

	// Pass 1 crashes before task 2's second arm: task 1 has both A0 & A1; task 2 has only A1.
	err := RunPilot(ctx1, baseOpts(cancel1, &cellCalls, []string{"fit_window"}, false))
	if err == nil {
		t.Fatal("expected interrupted pass 1 to return context.Canceled")
	}
	recs1 := readPilotRecords(t, out)
	if len(recs1) != 3 {
		t.Fatalf("pass 1 wrote %d records, want 3 (t1:A0, t1:A1, t2:A1)", len(recs1))
	}

	// Pass 2 resumes with identical inputs: task 1 must be skipped; task 2's orphaned A1 must be marked void and
	// both A1 and A0 of task 2 must run fresh in this session.
	resumeCells := 0
	if err := RunPilot(context.Background(), baseOpts(nil, &resumeCells, []string{"fit_window"}, true)); err != nil {
		t.Fatalf("resume pass 2: %v", err)
	}
	if resumeCells != 2 {
		t.Fatalf("resume pass 2 ran %d cells, want 2 (only task 2's two arms)", resumeCells)
	}
	recs2 := readPilotRecords(t, out)
	if len(recs2) != 5 {
		t.Fatalf("after resume pass 2: %d total lines, want 5 (1 void + 4 counted)", len(recs2))
	}
	var counted []string
	voidCount := 0
	for _, r := range recs2 {
		if r.CellKey == "" {
			t.Fatalf("record missing cell_key: %+v", r)
		}
		if r.Run.Void != "" {
			voidCount++
			continue
		}
		counted = append(counted, fmt.Sprintf("%d:%s", r.Task, r.Run.Arm))
	}
	if voidCount != 1 {
		t.Fatalf("voidCount = %d, want 1 orphaned pre-crash record voided", voidCount)
	}
	if want := []string{"1:A0", "1:A1", "2:A1", "2:A0"}; !slices.Equal(counted, want) {
		t.Fatalf("counted runs = %v, want %v", counted, want)
	}

	// Pass 3 changes A1's Settings (changing A1's CellKey, while A0's CellKey is unchanged!): because each task is
	// paired, BOTH tasks must void their prior records and re-run whole rather than keeping A0 from pass 1/2 beside
	// new A1 from pass 3.
	changedCells := 0
	if err := RunPilot(context.Background(), baseOpts(nil, &changedCells, []string{"fit_window", "stop_repeats"}, true)); err != nil {
		t.Fatalf("resume pass 3 after settings change: %v", err)
	}
	if changedCells != 4 {
		t.Fatalf("after A1 setting change, paired resume ran %d cells, want 4 (both paired tasks re-run whole)", changedCells)
	}
	recs3 := readPilotRecords(t, out)
	counted3 := 0
	for _, r := range recs3 {
		if r.Run.Void == "" {
			counted3++
		}
	}
	if counted3 != 4 {
		t.Fatalf("counted runs after pass 3 = %d, want 4", counted3)
	}
}

// TestRunPilotResumeSingleArmGranular verifies that a single-arm job (lone A1 with repeats, no cross-arm pairing)
// resumes at individual (task, rep) granularity.
func TestRunPilotResumeSingleArmGranular(t *testing.T) {
	t.Setenv("GOFLAGS", "")
	f := newFixture(t)
	mirrors := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", "--mirror", f.src, filepath.Join(mirrors, "m.git")).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	t.Setenv("TACK_FAKE_TACK", "1")

	out := t.TempDir()
	serveLog := filepath.Join(out, "serve.log")
	os.WriteFile(serveLog, nil, 0o644)

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	cells1 := 0
	mkOpts := func(cancelFn func(), cells *int, resume bool) Options {
		return Options{
			Tasks:          []Task{f.task},
			Mirrors:        mirrors,
			A1:             os.Args[0],
			A1Arms:         []Arm{{Name: "A1", Settings: []string{"fit_window"}}},
			A1Reps:         2,
			Resume:         resume,
			TackRev:        "rev-1",
			ServerIdentity: "serve-v1|model-v1",
			Cell: func(context.Context) (string, string) {
				*cells++
				if cancelFn != nil && *cells == 2 {
					cancelFn()
				}
				return "clean", ""
			},
			Server:   Server{BaseURL: "http://x", Model: "qwen", Context: 16384},
			ServeLog: serveLog,
			Out:      out,
			MinFree:  1,
			Cap:      time.Minute,
			Log:      io.Discard,
		}
	}

	if err := RunPilot(ctx1, mkOpts(cancel1, &cells1, false)); err == nil {
		t.Fatal("expected pass 1 to cancel before rep 2")
	}
	if recs := readPilotRecords(t, out); len(recs) != 1 || recs[0].Rep != 1 {
		t.Fatalf("pass 1 records: %+v", recs)
	}

	cells2 := 0
	if err := RunPilot(context.Background(), mkOpts(nil, &cells2, true)); err != nil {
		t.Fatalf("resume pass 2: %v", err)
	}
	if cells2 != 1 {
		t.Fatalf("single-arm resume ran %d cells, want 1 (rep 2 only)", cells2)
	}
	recs2 := readPilotRecords(t, out)
	if len(recs2) != 2 || recs2[0].Rep != 1 || recs2[1].Rep != 2 || recs2[0].Run.Void != "" || recs2[1].Run.Void != "" {
		t.Fatalf("single-arm resumed records: %+v", recs2)
	}
}
