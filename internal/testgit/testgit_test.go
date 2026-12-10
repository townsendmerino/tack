package testgit

import (
	"os"
	"testing"
)

func TestIsolateUnsetsOnlyGitVariables(t *testing.T) {
	t.Setenv("GIT_DIR", "/nonexistent/.git")
	t.Setenv("GIT_WORK_TREE", "")
	t.Setenv("GITHUB_ACTIONS_PROBE", "kept")
	Isolate()
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE"} {
		if v, ok := os.LookupEnv(name); ok {
			t.Errorf("%s is still set, to %q", name, v)
		}
	}
	if os.Getenv("GITHUB_ACTIONS_PROBE") != "kept" {
		t.Error("a variable that is not git's was unset")
	}
}
