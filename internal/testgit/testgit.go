// Package testgit keeps a test binary's git commands on the repositories its tests make.
package testgit

import (
	"os"
	"strings"
)

// Isolate unsets every GIT_* variable in the process. A package whose tests run git calls it from TestMain before
// m.Run (tools/touched fails one that does not): a git hook exports GIT_DIR, which would point those commands,
// `git init` among them, at the repository the hook runs in. It covers the git the code under test runs too.
func Isolate() {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GIT_") {
			os.Unsetenv(name)
		}
	}
}
