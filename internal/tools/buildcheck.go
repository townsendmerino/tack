package tools

import (
	"os"
	"path/filepath"
)

// BuildCheck is the command that checks the workspace at root builds, or "" when tack knows none for it. `tack doctor`
// and [run] preflight run it in the sandbox, so it must build and run no tests: a test suite that fails before the fix
// would read as the environment's failure. declared is the build check the owner named for the workspace ([[verify]]
// build, config.Config.VerifyBuild), used as given; its [[verify]] commands, which may be tests, are never used here.
// Without one it is Go's build where there is a go.mod at the root, which writes nothing into root (-o /dev/null
// discards what a main package would leave there).
func BuildCheck(root, declared string) string {
	if declared != "" {
		return declared
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
		return "go build -o /dev/null ./..."
	}
	return ""
}
