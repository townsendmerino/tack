package snapshot

import (
	"os"
	"testing"

	"github.com/townsendmerino/tack/internal/testgit"
)

func TestMain(m *testing.M) {
	testgit.Isolate()
	os.Exit(m.Run())
}
