package tools

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBuildCheck: the build check the owner declared for the workspace is used as given, in a Go workspace too; without
// one, Go's build where there is a go.mod, writing nothing; with neither, none. It takes no test command at all: the
// workspace's [[verify]] commands never reach it.
func TestBuildCheck(t *testing.T) {
	goWS, plain := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(goWS, "go.mod"), []byte("module m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, root, declared, want string
	}{
		{"declared, not Go", plain, "make build", "make build"},
		{"declared, Go", goWS, "make build", "make build"},
		{"Go", goWS, "", "go build -o /dev/null ./..."},
		{"neither", plain, "", ""},
	} {
		if got := BuildCheck(c.root, c.declared); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
