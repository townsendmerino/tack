package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestGitRunningTestsMustIsolate(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const runs = "package p\n\nfunc f() { run(t, dir, \"git\", \"init\") }\n"
	const main = "package p\n\nfunc TestMain(m *testing.M) { testgit.Isolate(); m.Run() }\n"
	write("bare/a_test.go", runs)
	write("tagged/a_test.go", "//go:build never\n\n"+runs)
	write("helper/a_test.go", runs+"\nfunc setup() { testgit.Isolate() }\n") // not from TestMain
	write("good/a_test.go", runs)
	write("good/main_test.go", main)
	write("quiet/a_test.go", "package p\n\nconst s = \"git\"\n")
	write("testdata/a_test.go", runs)
	got, err := unisolated(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"bare", "helper", "tagged"}; !slices.Equal(got, want) {
		t.Errorf("unisolated = %q, want %q", got, want)
	}
}
