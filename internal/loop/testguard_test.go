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
		{"another test edited", "p/a_test.go", strings.Replace(guardGo, "B() != 2", "B() != 3", 1), onlyA, "", "p/a_test.go"},
		{"a comment added", "p/a_test.go", strings.Replace(guardGo, "func TestA(", "// A's test.\nfunc TestA(", 1), onlyA, "", "p/a_test.go"},
		{"a pytest skip decorator", "py/test_m.py", strings.Replace(guardPy, "def test_x", "@pytest.mark.skip\ndef test_x", 1), onlyX, "skip", ""},
		{"a pytest assertion changed", "py/test_m.py", strings.Replace(guardPy, "x() == 1", "True", 1), onlyX, "test_x", ""},
		{"a new test file", "p/b_test.go", "package p\n", onlyA, "", "p/b_test.go"},
		{"with no names known, any test change is named", "py/test_m.py", strings.Replace(guardPy, "y() == 2", "True", 1), nil, "test_y", ""},
		{"ignored directories are not read", ".git/x_test.go", "", onlyA, "", ""},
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
