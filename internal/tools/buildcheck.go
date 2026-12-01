package tools

import (
	"os"
	"path/filepath"
)

// BuildCheck is the command that checks the workspace at root builds, or "" when tack knows none for it. `tack doctor`
// and [run] preflight run it in the sandbox. declared is the workspace's own verification commands from the owner's
// config ([[verify]], config.Config.VerifyCommands): the first of them is the check when there is one, since the owner
// named it for this workspace. Otherwise it is Go's build where there is a go.mod at the root, which writes nothing into
// root (-o /dev/null discards what a main package would leave there).
func BuildCheck(root string, declared []string) string {
	if len(declared) > 0 {
		return declared[0]
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
		return "go build -o /dev/null ./..."
	}
	return ""
}
