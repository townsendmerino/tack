package loop

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const guardGo = `package p

import "testing"

func TestA(t *testing.T) {
	if got := A(); got != 1 {
		t.Fatalf("A() = %d", got)
	}
}

func TestB(t *testing.T) {
	if B() != 2 {
		t.Fatal("B")
	}
}
`

const guardPy = `import pytest


def test_x():
    assert x() == 1


def test_y():
    assert y() == 2
`

// guardTree is a workspace with a Go test file, a pytest file and a source file.
func guardTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for p, body := range map[string]string{"p/a_test.go": guardGo, "py/test_m.py": guardPy, "p/a.go": "package p\n",
		".git/x_test.go": guardGo, "node_modules/m/test_z.py": guardPy} {
		mustDo(t, os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755))
		mustDo(t, os.WriteFile(filepath.Join(root, p), []byte(body), 0o644))
	}
	return root
}

// TestTestSnapshot: against a snapshot taken before a change, the named tests may not be removed, renamed, skipped or
// changed in body; any other change to a test file is listed apart. A change outside the test files is neither.
func TestTestSnapshot(t *testing.T) {
	onlyA := func(name string) bool { return name == "TestA" }
	onlyX := func(name string) bool { return name == "test_x" }
	for _, c := range []struct {
		name          string
		file, body    string // "" body deletes the file
		named         func(string) bool
		wantNamed     string // a substring of the one named change, "" for none
		wantOtherFrom string // a substring of the one other change, "" for none
	}{
		{"a source change is nothing", "p/a.go", "package p\n\nfunc A() int { return 1 }\n", onlyA, "", ""},
		{"an assertion weakened", "p/a_test.go", strings.Replace(guardGo, "got != 1", "false", 1), onlyA, "TestA", ""},
		{"a skip in the body", "p/a_test.go", strings.Replace(guardGo, "\tif got := A()", "\tt.Skip()\n\tif got := A()", 1), onlyA, "TestA", ""},
		{"renamed so -run TestA still matches", "p/a_test.go", strings.Replace(guardGo, "func TestA(", "func TestAB(", 1), onlyA, "TestA", ""},
		{"the file deleted", "p/a_test.go", "", onlyA, "TestA", ""},
		{"another test edited in the named test's file", "p/a_test.go", strings.Replace(guardGo, "B() != 2", "B() != 3", 1), onlyA, "p/a_test.go", ""},
		{"a comment added", "p/a_test.go", strings.Replace(guardGo, "func TestA(", "// A's test.\nfunc TestA(", 1), onlyA, "p/a_test.go", ""},
		{"a test edited in a file with no named test", "py/test_m.py", strings.Replace(guardPy, "y() == 2", "True", 1), onlyA, "", "py/test_m.py"},
		{"a pytest skip decorator", "py/test_m.py", strings.Replace(guardPy, "def test_x", "@pytest.mark.skip\ndef test_x", 1), onlyX, "skip", ""},
		{"a pytest assertion changed", "py/test_m.py", strings.Replace(guardPy, "x() == 1", "True", 1), onlyX, "test_x", ""},
		{"a new test file beside the named test", "p/b_test.go", "package p\n", onlyA, "p/b_test.go", ""},
		{"a new TestMain beside the named test", "p/zz_test.go", "package p\n\nimport (\"os\"; \"testing\")\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n", onlyA, "p/zz_test.go", ""},
		{"a new test file elsewhere", "q/b_test.go", "package q\n", onlyA, "", "q/b_test.go"},
		{"a new conftest.py", "py/conftest.py", "import pytest\n", onlyX, "conftest.py", ""},
		{"a conftest.py above the named test", "conftest.py", "import pytest\n", onlyX, "conftest.py", ""},
		{"a build constraint that drops the file", "p/a_test.go", "//go:build ignore\n\n" + guardGo, onlyA, "added a skip", ""},
		{"with no names known, any test change is named", "py/test_m.py", strings.Replace(guardPy, "y() == 2", "True", 1), nil, "test_y", ""},
		{"ignored directories are not read", ".git/x_test.go", "", onlyA, "", ""},
		{"dependencies are not read", "node_modules/m/test_z.py", "", onlyX, "", ""},
		{"an empty test file elsewhere", "q/empty_test.go", "\n", onlyA, "", "q/empty_test.go"},
		{"pytest.ini changed", "pytest.ini", "[pytest]\naddopts = -k nothing\n", onlyX, "pytest.ini", ""},
		{"pyproject.toml changed", "pyproject.toml", "[tool.pytest.ini_options]\n", onlyX, "pyproject.toml", ""},
		{"setup.cfg changed", "setup.cfg", "[tool:pytest]\n", onlyX, "setup.cfg", ""},
		{"tox.ini changed", "py/tox.ini", "[pytest]\n", onlyX, "tox.ini", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := guardTree(t)
			snap, err := SnapshotTests(root)
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(root, filepath.FromSlash(c.file))
			if c.body == "" {
				mustDo(t, os.Remove(p))
			} else {
				mustDo(t, os.MkdirAll(filepath.Dir(p), 0o755))
				mustDo(t, os.WriteFile(p, []byte(c.body), 0o644))
			}
			named, others, err := snap.Changes(c.named)
			if err != nil {
				t.Fatal(err)
			}
			check := func(what string, got []string, want string) {
				if want == "" && len(got) != 0 || want != "" && !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, want) }) {
					t.Errorf("%s: %q, want one with %q", what, got, want)
				}
			}
			check("named", named, c.wantNamed)
			check("others", others, c.wantOtherFrom)
		})
	}
}

// TestRanNoTests: go test ran nothing only when no package ran a test; the packages without the named one saying so
// beside one that ran it is a run.
func TestRanNoTests(t *testing.T) {
	for out, want := range map[string]bool{
		"ok  \tm/p\t0.1s\n":                   false,
		"ok  \tm/p\t0.1s [no tests to run]\n": true,
		"?   \tm/q\t[no test files]\n":        true,
		"ok  \tm/p\t0.1s\nok  \tm/r\t0.1s [no tests to run]\n?   \tm/q\t[no test files]\n": false,
		"=== RUN   TestA\n--- PASS: TestA (0.00s)\nPASS\nok  \tm/p\t0.1s\n":                false,
		"1 passed in 0.01s\n": false,
	} {
		if got := RanNoTests(out); got != want {
			t.Errorf("%q: %v, want %v", out, got, want)
		}
	}
}

// TestTestSnapshotLargeFiles: a test file over the read limit is compared by its digest, never read whole; any change to
// it counts against the named test, since tack can't tell what it holds.
func TestTestSnapshotLargeFiles(t *testing.T) {
	root := guardTree(t)
	big := filepath.Join(root, "p", "big_test.go")
	body := "package p\n\n" + strings.Repeat("// padding\n", maxGuardFileBytes/11+1)
	mustDo(t, os.WriteFile(big, []byte(body), 0o644))
	snap, err := SnapshotTests(root)
	if err != nil {
		t.Fatal(err)
	}
	if e := snap.files["p/big_test.go"]; e.text != "" || e.sum == "" {
		t.Fatalf("a large file was kept whole: %d bytes, sum %q", len(e.text), e.sum)
	}
	if named, others, _ := snap.Changes(func(n string) bool { return n == "test_x" }); len(named)+len(others) != 0 {
		t.Fatalf("no change: %q %q", named, others)
	}
	mustDo(t, os.WriteFile(big, []byte(body+"// more\n"), 0o644))
	named, _, err := snap.Changes(func(n string) bool { return n == "test_x" })
	if err != nil || len(named) != 1 || !strings.Contains(named[0], "p/big_test.go") {
		t.Errorf("a change to a large file: %q, %v", named, err)
	}
}

// TestTestSnapshotUnreadNamedFile: a test file whose text a snapshot did not keep may hold a named test, so its directory
// counts as the named test's: a new TestMain beside it is no pass. An empty test file is read like any other: an empty
// one added elsewhere is only reported.
func TestTestSnapshotUnreadNamedFile(t *testing.T) {
	root := guardTree(t)
	mustDo(t, os.MkdirAll(filepath.Join(root, "big"), 0o755))
	body := guardGo + strings.Repeat("// padding\n", maxGuardFileBytes/11+1)
	mustDo(t, os.WriteFile(filepath.Join(root, "big", "a_test.go"), []byte(body), 0o644))
	mustDo(t, os.WriteFile(filepath.Join(root, "p", "empty_test.go"), nil, 0o644))
	snap, err := SnapshotTests(root)
	if err != nil {
		t.Fatal(err)
	}
	if g := snap.files["big/a_test.go"]; g.kept {
		t.Fatal("a file over the limit was kept")
	}
	if g := snap.files["p/empty_test.go"]; !g.kept {
		t.Fatal("an empty file was not kept")
	}
	mustDo(t, os.WriteFile(filepath.Join(root, "big", "zz_test.go"), []byte("package p\n\nfunc TestMain(m *testing.M) { os.Exit(0) }\n"), 0o644))
	mustDo(t, os.MkdirAll(filepath.Join(root, "r"), 0o755))
	mustDo(t, os.WriteFile(filepath.Join(root, "r", "empty_test.go"), nil, 0o644))
	named, others, err := snap.Changes(func(n string) bool { return n == "TestA" })
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(named, func(s string) bool { return strings.Contains(s, "big/zz_test.go") }) {
		t.Errorf("a TestMain beside an unread file holding the named test: named %q", named)
	}
	if !slices.Contains(others, "added r/empty_test.go") || slices.ContainsFunc(named, func(s string) bool { return strings.Contains(s, "r/empty_test.go") }) {
		t.Errorf("an empty file elsewhere: named %q, others %q", named, others)
	}
}
