package tools

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFingerprint: a change to a file, a new one and a removal each give a new fingerprint; reading does not, and
// neither does anything .gitignore files ignore or the walks skip.
func TestFingerprint(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "build/\n*.log\n")
	write("sub/a.go", "package a\n")
	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	last, ok := ws.Fingerprint()
	if !ok {
		t.Fatal("no fingerprint")
	}
	for _, c := range []struct {
		what    string
		do      func()
		changes bool
	}{
		{"nothing", func() { os.ReadFile(filepath.Join(root, "sub/a.go")) }, false},
		{"an ignored file", func() { write("run.log", "x") }, false},
		{"an ignored directory", func() { write("build/out", "x") }, false},
		{"a skipped directory", func() { write(".git/index", "x") }, false},
		{"a longer file", func() { write("sub/a.go", "package a\n\nvar x int\n") }, true},
		{"a new file", func() { write("sub/b.go", "package a\n") }, true},
		{"a removal", func() { os.Remove(filepath.Join(root, "sub/b.go")) }, true},
		{"a secrets file the workspace does not ignore", func() { write(".env", "A=1") }, true},
	} {
		c.do()
		now, ok := ws.Fingerprint()
		if !ok || (now != last) != c.changes {
			t.Errorf("%s: changed %v, want %v", c.what, now != last, c.changes)
		}
		last = now
	}
}
