package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestGoWorkUses: use directives in both forms, quoted or not, with comments dropped.
func TestGoWorkUses(t *testing.T) {
	got := goWorkUses("go 1.27\n\nuse (\n\t.\n\t../aikit // the primitives\n\t\"../aikit/chunk/treesitter\"\n)\nuse ./tools\n// use ../not\n")
	if want := []string{".", "../aikit", "../aikit/chunk/treesitter", "./tools"}; !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
}

// TestGoWorkEnv: no go.work leaves Go's choice; one naming only the workspace's own directories does too; one naming a
// sibling outside the sandbox turns GOWORK off with a note that names it and how to grant it; the owner's [sandbox] read
// covering that sibling leaves Go's choice; and a go.work above the workspace counts as Go would find it.
func TestGoWorkEnv(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws, sib := filepath.Join(top, "ken"), filepath.Join(top, "aikit")
	for _, d := range []string{ws, sib, filepath.Join(ws, "tools")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	work := func(dir, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "go.work"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if env, note := goWorkEnv(ws, nil); env != "" || note != "" {
		t.Fatalf("no go.work: %q, %q", env, note)
	}
	work(ws, "go 1.27\nuse (\n\t.\n\t./tools\n)\n")
	if env, _ := goWorkEnv(ws, nil); env != "" {
		t.Fatalf("only the workspace's own modules: %q", env)
	}
	work(ws, "go 1.27\nuse (\n\t.\n\t../aikit\n)\n")
	env, note := goWorkEnv(ws, nil)
	if env != "GOWORK=off" || !strings.Contains(note, "../aikit") || !strings.Contains(note, "[sandbox] read") || !strings.Contains(note, sib) {
		t.Fatalf("a sibling outside the sandbox: %q, %q", env, note)
	}
	if env, _ := goWorkEnv(ws, []string{sib}); env != "" {
		t.Fatalf("the owner granted the sibling: %q", env)
	}
	if err := os.Remove(filepath.Join(ws, "go.work")); err != nil {
		t.Fatal(err)
	}
	work(top, "go 1.27\nuse (\n\t./ken\n\t./aikit\n)\n")
	if env, _ := goWorkEnv(ws, nil); env != "GOWORK=off" {
		t.Fatalf("a go.work above the workspace naming its sibling: %q", env)
	}
}
