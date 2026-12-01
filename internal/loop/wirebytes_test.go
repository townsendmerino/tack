package loop

import (
	"context"
	"errors"
	"testing"

	"github.com/townsendmerino/tack/internal/server"
)

// plainServer is a server.Server that is not a Sizer; sizerServer is one.
type plainServer struct{ server.Server }

type sizerServer struct {
	plainServer
	n   int
	err error
}

func (s sizerServer) WireBytes(server.Request) (int, error) { return s.n, s.err }

// TestWireBytesIsZeroUnlessTheServerSays: a server that cannot size a request, or fails to, leaves request.sent's bytes at 0,
// so the field is never a guess.
func TestWireBytesIsZeroUnlessTheServerSays(t *testing.T) {
	_ = context.Background()
	if n := wireBytes(plainServer{}, server.Request{}); n != 0 {
		t.Errorf("a server that is not a Sizer gave %d", n)
	}
	if n := wireBytes(sizerServer{n: 321}, server.Request{}); n != 321 {
		t.Errorf("a Sizer saying 321 gave %d", n)
	}
	if n := wireBytes(sizerServer{n: 321, err: errors.New("no")}, server.Request{}); n != 0 {
		t.Errorf("a Sizer that failed gave %d", n)
	}
}
