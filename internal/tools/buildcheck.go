package tools

import (
	"os"
	"path/filepath"
)

// BuildCheck is the command that checks the workspace at root builds, or "" when tack knows none for it: Go's build
// where there is a go.mod at the root. `tack doctor` and [run] preflight run it in the sandbox. It writes nothing into
// root: -o /dev/null discards what a main package would otherwise leave there.
func BuildCheck(root string) string {
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
		return "go build -o /dev/null ./..."
	}
	return ""
}
