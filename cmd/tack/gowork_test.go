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
	if env, note := goWorkEnv(ws, nil, ""); env != "" || note != "" {
		t.Fatalf("no go.work: %q, %q", env, note)
	}
	work(ws, "go 1.27\nuse (\n\t.\n\t./tools\n)\n")
	if env, _ := goWorkEnv(ws, nil, ""); env != "" {
		t.Fatalf("only the workspace's own modules: %q", env)
	}
	work(ws, "go 1.27\nuse (\n\t.\n\t../aikit\n)\n")
	env, note := goWorkEnv(ws, nil, "")
	if env != "GOWORK=off" || !strings.Contains(note, "../aikit") || !strings.Contains(note, "[sandbox] read") ||
		!strings.Contains(note, realPath(sib)) {
		t.Fatalf("a sibling outside the sandbox: %q, %q", env, note)
	}
	if env, _ := goWorkEnv(ws, []string{sib}, ""); env != "" {
		t.Fatalf("the owner granted the sibling (paths through the symlink): %q", env)
	}
	work(ws, "go 1.27\nuse .\nreplace example.com/x => ../x\n")
	if env, note := goWorkEnv(ws, nil, ""); env != "GOWORK=off" || !strings.Contains(note, "../x") {
		t.Fatalf("a local replace outside the sandbox: %q, %q", env, note)
	}
	if err := os.Remove(filepath.Join(ws, "go.work")); err != nil {
		t.Fatal(err)
	}
	work(top, "go 1.27\nuse (\n\t./ken\n)\n")
	if env, note := goWorkEnv(ws, nil, ""); env != "GOWORK=off" || !strings.Contains(note, "outside the workspace") {
		t.Fatalf("a go.work above the workspace, naming only it: %q, %q", env, note)
	}
	if env, _ := goWorkEnv(ws, []string{top}, ""); env != "" {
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
	if env, note := goWorkEnv(ken, nil, ""); env != "GOWORK=off" || !strings.Contains(note, "names ../aikit") {
		t.Fatalf("ken: %q, %q", env, note)
	}
	if env, note := goWorkEnv(fin, nil, ""); env != "GOWORK=off" || !strings.Contains(note, "outside the workspace") ||
		!strings.Contains(note, realPath(tmcode)) {
		t.Fatalf("fin, falling through to tmcode/go.work: %q, %q", env, note)
	}
	for _, ws := range []string{ken, fin} {
		if env, note := goWorkEnv(ws, []string{tmcode}, ""); env != "" {
			t.Fatalf("%s with tmcode granted: %q, %q", ws, env, note)
		}
	}
}

// TestGoWorkEnvAtFollowsGosOwnLookup: the decision is per command, from the directory it starts in, by Go's rule: the
// first go.work walking up from there, or $GOWORK. A stray go.work under examples/ naming an outside directory turns
// GOWORK off for a command started in examples/ and leaves a command at the root alone; a subdirectory's go.work naming
// only its own modules leaves Go's choice; GOWORK=off inherited uses none; an inherited GOWORK path outside the sandbox
// turns it off. The same directories give the same answer every time: no walk, no bound.
func TestGoWorkEnvAtFollowsGosOwnLookup(t *testing.T) {
	top := t.TempDir()
	ws := filepath.Join(top, "repo")
	examples, tools := filepath.Join(ws, "examples"), filepath.Join(ws, "tools")
	for _, d := range []string{examples, tools, filepath.Join(examples, "deep", "er")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(examples, "go.work"), "go 1.27\nuse (\n\t.\n\t"+filepath.Join(top, "elsewhere")+"\n)\n")
	write(filepath.Join(tools, "go.work"), "go 1.27\nuse .\n")
	cases := []struct {
		name, dir, gowork, want string
	}{
		{"the root, with a stray go.work below", ws, "", ""},
		{"examples, naming an outside directory", examples, "", "GOWORK=off"},
		{"deep under examples: the same go.work", filepath.Join(examples, "deep", "er"), "", "GOWORK=off"},
		{"tools, naming only itself", tools, "", ""},
		{"examples, GOWORK=off inherited", examples, "off", ""},
		{"the root, GOWORK naming examples' go.work", ws, filepath.Join(examples, "go.work"), "GOWORK=off"},
		{"the root, GOWORK naming a file outside", ws, filepath.Join(top, "outside.work"), "GOWORK=off"},
		{"examples, a relative GOWORK: Go refuses it itself", examples, "go.work", ""},
		{"examples, GOWORK=auto: the default lookup", examples, "auto", "GOWORK=off"},
		{"the root, GOWORK=auto: the default lookup", ws, "auto", ""},
	}
	write(filepath.Join(top, "outside.work"), "go 1.27\nuse ./repo\n")
	for _, c := range cases {
		for range 2 { // deterministic: the same answer twice
			if env, note := goWorkEnvAt(c.dir, ws, nil, c.gowork); env != c.want || (env == "") != (note == "") {
				t.Errorf("%s: %q, %q; want %q, with a note exactly when off", c.name, env, note, c.want)
			}
		}
	}
	// The session's note is the root's decision, as #260 had it: with a go.work above the root, the root uses it, and it
	// is outside the workspace.
	write(filepath.Join(top, "go.work"), "go 1.27\nuse ./repo\n")
	if env, note := goWorkEnv(ws, nil, ""); env != "GOWORK=off" || !strings.Contains(note, "outside the workspace") {
		t.Errorf("the session's note: %q, %q", env, note)
	}
	// The note follows the GOWORK commands inherit: off means no note, and one naming examples' go.work names that file.
	if env, note := goWorkEnv(ws, nil, "off"); env != "" || note != "" {
		t.Errorf("the session's note with GOWORK=off inherited: %q, %q", env, note)
	}
	if _, note := goWorkEnv(ws, nil, filepath.Join(examples, "go.work")); !strings.Contains(note, filepath.Join(examples, "go.work")) {
		t.Errorf("the session's note with GOWORK naming examples' go.work: %q", note)
	}
}
