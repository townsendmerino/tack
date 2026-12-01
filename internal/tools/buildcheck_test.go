package tools

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBuildCheck: a workspace's first declared [[verify]] command is its build check, in a Go workspace too; without one,
// Go's build where there is a go.mod, writing nothing; with neither, none.
func TestBuildCheck(t *testing.T) {
	goWS, plain := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(goWS, "go.mod"), []byte("module m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, root string
		declared   []string
		want       string
	}{
		{"declared, not Go", plain, []string{"make check", "./scripts/test.sh"}, "make check"},
		{"declared, Go", goWS, []string{"make check"}, "make check"},
		{"Go", goWS, nil, "go build -o /dev/null ./..."},
		{"neither", plain, nil, ""},
	} {
		if got := BuildCheck(c.root, c.declared); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
