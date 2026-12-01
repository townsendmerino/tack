package loop

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

var updateRequests = flag.Bool("update-requests", false, "rewrite testdata/requests-sent.golden from this code's requests")

// TestRequestsSentAreUnchanged: the bytes the server receives for a turn with a read and an answer are the golden ones,
// recorded before request.sent carried the prompt's estimate. What the status line shows is display only; it never
// reaches the model.
func TestRequestsSentAreUnchanged(t *testing.T) {
	h := newHarness(t, Budget{},
		goinfertest.Calls("Reading it.", "r1", "read", `{"path":"mcp/token_budget.go"}`),
		goinfertest.Says("It is a stub."))
	if _, err := h.sess.Turn(context.Background(), "What does applyTokenBudget do?"); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	for _, r := range h.script.Requests {
		got.Write(r)
		got.WriteByte('\n')
	}
	path := filepath.Join("testdata", "requests-sent.golden")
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
		t.Errorf("the requests changed:\n got %s\nwant %s", got.Bytes(), want)
	}
	if len(h.script.Requests) != 2 || len(h.payloads(proto.EvRequestSent)) != 2 {
		t.Fatalf("%d requests, %d request.sent", len(h.script.Requests), len(h.payloads(proto.EvRequestSent)))
	}
}
