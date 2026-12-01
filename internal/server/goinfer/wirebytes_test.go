package goinfer_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/server/goinfer"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestWireBytesIsTheBodyStreamPosts: the client's WireBytes is the length of the body the server receives from Stream, and
// calling it does not change what Stream then sends. The client is a server.Sizer.
func TestWireBytesIsTheBodyStreamPosts(t *testing.T) {
	var got []int
	var bodies []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, len(b))
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, goinfertest.SSEWithReuse("end_turn", 10, 0, 2, proto.ModelBlock{Type: "text", Text: "hi"}))
	}))
	defer ts.Close()
	c := goinfer.New("goinfer@test", ts.URL, "", ts.Client())
	var _ server.Sizer = c
	conv := &server.Conversation{Model: "tiny", MaxTokens: 16}
	if err := conv.BeginTurn("hello there", false); err != nil {
		t.Fatal(err)
	}
	req := conv.Request()
	n, err := c.WireBytes(req)
	if err != nil || n == 0 {
		t.Fatalf("WireBytes = %d, %v", n, err)
	}
	var streamed strings.Builder
	if _, err := c.Stream(context.Background(), req, func(d server.Delta) { streamed.WriteString(d.Text) }); err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "hi" {
		t.Fatalf("the delta callback saw %q, want the streamed text", streamed.String())
	}
	if len(got) != 1 || got[0] != n {
		t.Fatalf("Stream posted %v bytes; WireBytes said %d", got, n)
	}
	// Asking again, and after a send, gives the same size, and a second send posts the same bytes.
	if m, _ := c.WireBytes(req); m != n {
		t.Fatalf("WireBytes changed: %d then %d", n, m)
	}
	if _, err := c.Stream(context.Background(), req, func(server.Delta) {}); err != nil {
		t.Fatal(err)
	}
	if bodies[0] != bodies[1] {
		t.Fatal("the second send posted different bytes")
	}
}
