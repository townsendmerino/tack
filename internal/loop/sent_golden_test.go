package loop

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

var updateRequests = flag.Bool("update-requests", false, "rewrite testdata/requests-*.golden from this code's requests")

// requestsGolden compares the bodies the server received with testdata/name. The goldens were recorded on the code
// before request.sent carried the prompt's estimate (64f892d), so a match says the estimate never reached the model.
func requestsGolden(t *testing.T, h *harness, name string) {
	t.Helper()
	var got bytes.Buffer
	for _, r := range h.script.Requests {
		got.Write(r)
		got.WriteByte('\n')
	}
	path := filepath.Join("testdata", name)
	if *updateRequests {
		if err := os.WriteFile(path, got.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Errorf("%s: the requests changed:\n got %s\nwant %s", name, got.Bytes(), want)
	}
}

// TestRequestsSentAreUnchanged: what the status line shows is display only; the bytes the server receives are the
// golden ones in each of these sessions: a turn with a read and an answer; the same with no window, where nothing
// window-sized is computed; and one that compacts, fits results to the window and trips a request budget.
func TestRequestsSentAreUnchanged(t *testing.T) {
	read := goinfertest.Calls("Reading it.", "r1", "read", `{"path":"mcp/token_budget.go"}`)
	t.Run("a read and an answer", func(t *testing.T) {
		h := newHarness(t, Budget{}, read, goinfertest.Says("It is a stub."))
		if _, err := h.sess.Turn(context.Background(), "What does applyTokenBudget do?"); err != nil {
			t.Fatal(err)
		}
		if len(h.script.Requests) != 2 {
			t.Fatalf("%d requests", len(h.script.Requests))
		}
		requestsGolden(t, h, "requests-sent.golden")
	})
	t.Run("no window", func(t *testing.T) {
		h := newHarness(t, Budget{}, read, goinfertest.Says("It is a stub."))
		h.script.Window = 0
		if _, err := h.sess.Turn(context.Background(), "What does applyTokenBudget do?"); err != nil {
			t.Fatal(err)
		}
		if len(h.script.Requests) != 2 {
			t.Fatalf("%d requests", len(h.script.Requests))
		}
		requestsGolden(t, h, "requests-nowindow.golden")
	})
	t.Run("a compaction, fit_window and a budget", func(t *testing.T) {
		h := maskHarness(t, true, 120, goinfertest.Calls("", "t1", "read", bigRead), goinfertest.Calls("", "t2", "read", bigRead),
			goinfertest.Calls("", "t3", "read", bigRead), goinfertest.Says("ok"))
		h.sess.cfg.FitWindow = true
		h.sess.cfg.Budget.MaxRequests = 3
		stop, err := h.sess.Turn(context.Background(), "read it thrice")
		if err != nil {
			t.Fatal(err)
		}
		if len(h.script.Requests) != 3 || stop != "budget" {
			t.Fatalf("%d requests, stop %q; want 3 and a budget stop", len(h.script.Requests), stop)
		}
		requestsGolden(t, h, "requests-compaction.golden")
	})
}
