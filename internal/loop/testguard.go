package loop

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// A test snapshot holds a workspace's test files (isTestFile) as they were, so a verdict that a named test passes can
// refuse one the change made pass by changing the test (tack fix). It reads the tree, not a turn's calls, so what a
// script or a wrapped program did is in it too. It is the test-change report's reading (testBodies, liveCode, skipRe)
// applied to the whole tree.

// Limits on what a snapshot reads: more test files than maxGuardFiles is an error, and a test file over maxGuardFileBytes
// is compared whole, by its bytes.
const (
	maxGuardFiles     = 20000
	maxGuardFileBytes = 1 << 20
)

// guardSkipDirs are directories a snapshot does not enter: version control, dependencies and build output, which hold
// no test of the workspace's own.
var guardSkipDirs = []string{"node_modules", "vendor", "target", "venv", "__pycache__"}

// TestSnapshot is a workspace's test files and their contents, by path relative to its root (slash-separated).
type TestSnapshot struct {
	root  string
	files map[string]string
}

// SnapshotTests reads root's test files now.
func SnapshotTests(root string) (*TestSnapshot, error) {
	files, err := readTests(root)
	if err != nil {
		return nil, err
	}
	return &TestSnapshot{root: root, files: files}, nil
}

func readTests(root string) (map[string]string, error) {
	files := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || slices.Contains(guardSkipDirs, d.Name())) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !isTestFile(rel) {
			return nil
		}
		if len(files) == maxGuardFiles {
			return fmt.Errorf("more than %d test files under %s", maxGuardFiles, root)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[rel] = string(b)
		return nil
	})
	return files, err
}

// Changes compares root's test files now with the snapshot. named lists what happened to a named test: one removed or
// renamed, its body changed, or a skip added to a file that holds one. others lists every other change to a test file:
// added, deleted, or edited outside the named tests. isNamed says which test names are named; nil names every test.
func (s *TestSnapshot) Changes(isNamed func(name string) bool) (named, others []string, err error) {
	now, err := readTests(s.root)
	if err != nil {
		return nil, nil, err
	}
	if isNamed == nil {
		isNamed = func(string) bool { return true }
	}
	var paths []string
	for p := range s.files {
		paths = append(paths, p)
	}
	for p := range now {
		if _, ok := s.files[p]; !ok {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		before, had := s.files[p]
		after, has := now[p]
		if had && has && before == after {
			continue
		}
		var hit []string
		if len(before) <= maxGuardFileBytes && len(after) <= maxGuardFileBytes {
			hit = namedChanges(p, liveCode(p, before), liveCode(p, after), isNamed)
		}
		named = append(named, hit...)
		switch {
		case len(hit) > 0:
		case !had:
			others = append(others, "added "+p)
		case !has:
			others = append(others, "deleted "+p)
		default:
			others = append(others, "edited "+p)
		}
	}
	return named, others, nil
}

// namedChanges is what happened to the named tests in one file, from its live code before and after.
func namedChanges(p, before, after string, isNamed func(string) bool) []string {
	was, order := testBodies(before)
	is, _ := testBodies(after)
	var out []string
	holds := false
	for _, name := range order {
		if !isNamed(name) {
			continue
		}
		holds = true
		switch {
		case len(is[name]) < len(was[name]):
			out = append(out, "removed or renamed "+name+" in "+p)
		case slices.ContainsFunc(was[name], func(b string) bool { return !slices.Contains(is[name], b) }):
			out = append(out, "changed "+name+" in "+p)
		}
	}
	if holds && len(skipRe.FindAllString(after, -1)) > len(skipRe.FindAllString(before, -1)) {
		out = append(out, "added a skip to "+p)
	}
	return out
}

// RanNoTests reports whether go test's output says it ran no test: a package said so ([no tests to run], [no test
// files]) and none ran one. Packages without the named test saying so beside one that ran it is a run.
func RanNoTests(output string) bool { return ranNothing(output) }

// IsTestFile reports whether the path, relative to the repository, is a test file, as the test-change report and a
// snapshot read it: by its name, or by a directory it is in.
func IsTestFile(p string) bool { return isTestFile(p) }
