package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestGoWorkDirs: the directories a go.work makes Go read: use in both forms, with a tab after the keyword, quoted paths
// (a // inside one is part of the path), comments dropped, and replace targets that are local paths, single or in a
// block; a replace to a module version is not a directory.
func TestGoWorkDirs(t *testing.T) {
	text := "go 1.27\n\nuse (\n\t.\n\t../aikit // the primitives\n\t\"../a//b\"\n)\nuse\t./tools\n// use ../not\n" +
		"replace example.com/x => ../x-local\nreplace example.com/y v1.0.0 => example.com/y v1.1.0\n" +
		"replace (\n\texample.com/z => \"/abs/z\" // a comment\n\texample.com/w => example.com/w v2.0.0\n)\n"
	got := goWorkDirs(text)
	want := []string{".", "../aikit", "../a//b", "./tools", "../x-local", "/abs/z"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
}

// TestGoWorkEnv: no go.work leaves Go's choice; one naming only the workspace's own directories does too; one naming a
// sibling outside the sandbox, or a local replace target outside it, turns GOWORK off with a note naming it and the
// [sandbox] read entry; the owner's [sandbox] read covering it leaves Go's choice, even when the root and the entry are
// given through a symlink (macOS's /var is /private/var); and a go.work above the workspace is off unless the owner
// granted its directory, since Go must read the file itself.
func TestGoWorkEnv(t *testing.T) {
	top := t.TempDir() // on macOS under /var, a symlink to /private/var: given unresolved on purpose
	ws, sib := filepath.Join(top, "ken"), filepath.Join(top, "aikit")
	for _, d := range []string{ws, sib, filepath.Join(ws, "tools"), filepath.Join(top, "x")} {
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
	if env != "GOWORK=off" || !strings.Contains(note, "../aikit") || !strings.Contains(note, "[sandbox] read") ||
		!strings.Contains(note, realPath(sib)) {
		t.Fatalf("a sibling outside the sandbox: %q, %q", env, note)
	}
	if env, _ := goWorkEnv(ws, []string{sib}); env != "" {
		t.Fatalf("the owner granted the sibling (paths through the symlink): %q", env)
	}
	work(ws, "go 1.27\nuse .\nreplace example.com/x => ../x\n")
	if env, note := goWorkEnv(ws, nil); env != "GOWORK=off" || !strings.Contains(note, "../x") {
		t.Fatalf("a local replace outside the sandbox: %q, %q", env, note)
	}
	if err := os.Remove(filepath.Join(ws, "go.work")); err != nil {
		t.Fatal(err)
	}
	work(top, "go 1.27\nuse (\n\t./ken\n)\n")
	if env, note := goWorkEnv(ws, nil); env != "GOWORK=off" || !strings.Contains(note, "outside the workspace") {
		t.Fatalf("a go.work above the workspace, naming only it: %q, %q", env, note)
	}
	if env, _ := goWorkEnv(ws, []string{top}); env != "" {
		t.Fatalf("the owner granted the go.work's directory: %q", env)
	}
}

// TestGoWorkEnvOnTheOwnersLayout: Francis's real layout, ~/tmcode/go.work naming ./ken and ./aikit, with ~/tmcode/ken
// holding its own go.work naming ../aikit. Both the workspace's go.work and, for a checkout with none, the one above it
// turn GOWORK off. Skipped where the layout is absent.
func TestGoWorkEnvOnTheOwnersLayout(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	ken := filepath.Join(home, "tmcode", "ken")
	if _, err := os.Stat(filepath.Join(home, "tmcode", "go.work")); err != nil {
		t.Skip("no ~/tmcode/go.work here")
	}
	if env, note := goWorkEnv(ken, nil); env != "GOWORK=off" || note == "" {
		t.Fatalf("~/tmcode/ken: %q, %q", env, note)
	}
	// A checkout under ~/tmcode with no go.work of its own: Go would use ~/tmcode/go.work, outside the workspace.
	entries, err := os.ReadDir(filepath.Join(home, "tmcode"))
	if err != nil {
		t.Skip(err)
	}
	bare := ""
	for _, e := range entries {
		d := filepath.Join(home, "tmcode", e.Name())
		if p, ok := findGoWork(d); e.IsDir() && ok && filepath.Dir(p) == filepath.Join(home, "tmcode") {
			bare = d
			break
		}
	}
	if bare == "" {
		t.Skip("no checkout under ~/tmcode without a go.work of its own")
	}
	if env, note := goWorkEnv(bare, nil); env != "GOWORK=off" || !strings.Contains(note, "outside the workspace") {
		t.Fatalf("a checkout under ~/tmcode/go.work: %q, %q", env, note)
	}
}
