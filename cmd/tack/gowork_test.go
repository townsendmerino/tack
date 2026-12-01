package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

// TestGoWorkEnvOnTheOwnersLayout: Francis's layout, built in a temporary directory so it runs anywhere: tmcode/go.work
// naming ./ken and ./aikit, tmcode/ken holding its own go.work naming ../aikit, and tmcode/fin, a module with none of its
// own. ken's go.work names a sibling; fin falls through to tmcode/go.work, a file outside the workspace that Go must
// read. Both turn GOWORK off, and the owner granting tmcode in [sandbox] read lets both use their go.work.
func TestGoWorkEnvOnTheOwnersLayout(t *testing.T) {
	tmcode := filepath.Join(t.TempDir(), "tmcode")
	files := map[string]string{
		"go.work":                       "go 1.27.2\n\nuse (\n\t./ken\n\t./aikit\n\t./aikit/chunk/treesitter\n)\n",
		"ken/go.mod":                    "module github.com/townsendmerino/ken\n",
		"ken/go.work":                   "go 1.27.4\n\nuse (\n\t.\n\t../aikit\n\t../aikit/chunk/treesitter\n)\n",
		"aikit/go.mod":                  "module github.com/townsendmerino/aikit\n",
		"aikit/chunk/treesitter/go.mod": "module github.com/townsendmerino/aikit/chunk/treesitter\n",
		"fin/go.mod":                    "module example.com/fin\n",
	}
	for name, body := range files {
		p := filepath.Join(tmcode, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ken, fin := filepath.Join(tmcode, "ken"), filepath.Join(tmcode, "fin")
	if env, note := goWorkEnv(ken, nil); env != "GOWORK=off" || !strings.Contains(note, "names ../aikit") {
		t.Fatalf("ken: %q, %q", env, note)
	}
	if env, note := goWorkEnv(fin, nil); env != "GOWORK=off" || !strings.Contains(note, "outside the workspace") ||
		!strings.Contains(note, realPath(tmcode)) {
		t.Fatalf("fin, falling through to tmcode/go.work: %q, %q", env, note)
	}
	for _, ws := range []string{ken, fin} {
		if env, note := goWorkEnv(ws, []string{tmcode}); env != "" {
			t.Fatalf("%s with tmcode granted: %q, %q", ws, env, note)
		}
	}
}

// TestGoWorkEnvSeesASubdirectory: a go.work below the workspace root applies to commands run under it, so one there
// naming a directory outside the sandbox turns GOWORK off too, even with no go.work at or above the root. One where Go
// itself does not look (testdata, a name starting with . or _) or in vendored code or build output (vendor,
// node_modules, target, build, dist, out, bazel-*) does not count, so a fixture's go.work cannot switch off the root's.
func TestGoWorkEnvSeesASubdirectory(t *testing.T) {
	top := t.TempDir()
	ws := filepath.Join(top, "repo")
	skipped := []string{".cache/x", "_old/a", "pkg/testdata/fixture", "vendor/y", "node_modules/z", "target/t", "build/b",
		"dist/d", "out/o", "bazel-out/q"}
	for _, d := range append([]string{"tools"}, skipped...) {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// An absolute path, so every go.work below names a directory outside the workspace, whatever its depth.
	outside := "go 1.27\nuse (\n\t.\n\t" + filepath.Join(top, "elsewhere") + "\n)\n"
	for _, d := range skipped {
		if err := os.WriteFile(filepath.Join(ws, d, "go.work"), []byte(outside), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if env, note := goWorkEnv(ws, nil); env != "" {
		t.Fatalf("go.work only in skipped directories: %q, %q", env, note)
	}
	if err := os.WriteFile(filepath.Join(ws, "tools", "go.work"), []byte(outside), 0o644); err != nil {
		t.Fatal(err)
	}
	if env, note := goWorkEnv(ws, nil); env != "GOWORK=off" || !strings.Contains(note, filepath.Join("tools", "go.work")) {
		t.Fatalf("a go.work in tools/ naming a directory outside: %q, %q", env, note)
	}
}

// TestGoWorkWalkIsBounded: the walk below the root stops at its bounds. Past the entry or time bound it checks only the
// go.work at or above the root and says so in a note; a go.work deeper than the depth bound is not searched. Each with
// a go.work below that would otherwise turn GOWORK off.
func TestGoWorkWalkIsBounded(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "repo")
	deep := filepath.Join(ws, "a", "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if err := os.WriteFile(filepath.Join(ws, fmt.Sprintf("f%03d.go", i)), []byte("package p\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(deep, "go.work"), []byte("go 1.27\nuse ../../../../elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if env, _ := goWorkEnvWithin(ws, nil, walkLimits{entries: 1000, depth: 12, time: time.Minute}); env != "GOWORK=off" {
		t.Fatalf("unbounded enough: %q; want the deep go.work found", env)
	}
	for _, c := range []struct {
		name string
		lim  walkLimits
		cut  string
	}{
		{"entries", walkLimits{entries: 50, depth: 12, time: time.Minute}, "more than 50 entries"},
		{"time", walkLimits{entries: 1000, depth: 12, time: 0}, "more than 0s"},
		{"depth", walkLimits{entries: 1000, depth: 2, time: time.Minute}, ""},
	} {
		env, note := goWorkEnvWithin(ws, nil, c.lim)
		if env != "" || (c.cut == "") != (note == "") || !strings.Contains(note, c.cut) {
			t.Errorf("%s: %q, %q; want Go's choice and a note naming %q", c.name, env, note, c.cut)
		}
	}
}
