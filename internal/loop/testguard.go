package loop

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// A test snapshot holds a workspace's test files (isTestFile) as they were, so a verdict that a named test passes can
// refuse one the change made pass by changing the test (tack fix). It reads the tree, not a turn's calls, so what a
// script or a wrapped program did is in it too. It is the test-change report's reading (testBodies, liveCode, skipRe)
// applied to the whole tree.

// Limits on what a snapshot holds: more test files than maxGuardFiles is an error. A file's text is kept only while it
// is at most maxGuardFileBytes and the texts kept total at most maxGuardKeptBytes; past either, only its digest is, which
// is read in a stream, so memory stays bounded. A change to a file kept by digest alone counts against the named test,
// since what it holds can't be read.
const (
	maxGuardFiles     = 20000
	maxGuardFileBytes = 1 << 20
	maxGuardKeptBytes = 64 << 20
)

// guardSkipDirs are directories a snapshot does not enter, beside hidden ones: dependencies and build output, which hold
// no test of the workspace's own.
var guardSkipDirs = []string{"node_modules", "vendor", "target", "venv", "__pycache__"}

// guardConfigs are files a snapshot holds beside the test files: pytest's conftest.py and the files its settings can
// live in (addopts, python_functions, plugins), each of which can change what runs without touching a test.
var guardConfigs = []string{"conftest.py", "pytest.ini", "pyproject.toml", "setup.cfg", "tox.ini"}

// TestSnapshot is a workspace's test files and its guardConfigs files, by path relative to its root (slash-separated).
type TestSnapshot struct {
	root  string
	files map[string]guardFile
}

// guardFile is one file as a snapshot holds it: its SHA-256, and its text when the limits allowed (kept).
type guardFile struct {
	sum  string
	text string
	kept bool
}

// SnapshotTests reads root's test files now.
func SnapshotTests(root string) (*TestSnapshot, error) {
	files, err := readTests(root)
	if err != nil {
		return nil, err
	}
	return &TestSnapshot{root: root, files: files}, nil
}

func readTests(root string) (map[string]guardFile, error) {
	files := map[string]guardFile{}
	kept := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || slices.Contains(guardSkipDirs, d.Name())) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if !d.Type().IsRegular() || !isTestFile(rel) && !slices.Contains(guardConfigs, d.Name()) {
			return nil
		}
		if len(files) == maxGuardFiles {
			return fmt.Errorf("more than %d test files under %s", maxGuardFiles, root)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		keep := info.Size() <= maxGuardFileBytes && kept+int(info.Size()) <= maxGuardKeptBytes
		g, err := readGuardFile(p, keep)
		if err != nil {
			return err
		}
		kept += len(g.text)
		files[rel] = g
		return nil
	})
	return files, err
}

// readGuardFile is p's digest, read in a stream, and with keep its text too, unless the file has grown past
// maxGuardFileBytes since it was sized.
func readGuardFile(p string, keep bool) (guardFile, error) {
	f, err := os.Open(p)
	if err != nil {
		return guardFile{}, err
	}
	defer f.Close()
	h := sha256.New()
	var text bytes.Buffer
	w := io.Writer(h)
	if keep {
		w = io.MultiWriter(h, &limitedBuffer{b: &text, max: maxGuardFileBytes})
	}
	if _, err := io.Copy(w, f); err != nil {
		return guardFile{}, err
	}
	g := guardFile{sum: hex.EncodeToString(h.Sum(nil))}
	if keep && text.Len() <= maxGuardFileBytes {
		g.text, g.kept = text.String(), true
	}
	return g, nil
}

// limitedBuffer takes writes into b until it holds more than max bytes, then drops them: its holding more than max says
// the text was not kept whole.
type limitedBuffer struct {
	b   *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.b.Len() <= l.max {
		l.b.Write(p[:min(len(p), l.max+1-l.b.Len())])
	}
	return len(p), nil
}

// Changes compares root's test files now with the snapshot. named lists what counts against a named test's verdict:
//   - a named test removed or renamed, its body changed, or a skip added to a file that holds one (namedChanges);
//   - any test file added, deleted or edited in a directory that held a named test, or a test file not kept, which may
//     hold one: there a new TestMain or helper can change how it runs without touching it;
//   - any guardConfigs file added, deleted or edited, which can change what runs;
//   - any change to a file not kept, compared by its digest.
//
// others lists every other change to a test file. isNamed says which test names are named; nil names every test.
func (s *TestSnapshot) Changes(isNamed func(name string) bool) (named, others []string, err error) {
	now, err := readTests(s.root)
	if err != nil {
		return nil, nil, err
	}
	if isNamed == nil {
		isNamed = func(string) bool { return true }
	}
	namedDirs := map[string]bool{}
	var paths []string
	for p, g := range s.files {
		paths = append(paths, p)
		if _, order := testBodies(liveCode(p, g.text)); !g.kept || slices.ContainsFunc(order, isNamed) {
			namedDirs[path.Dir(p)] = true
		}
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
		if had && has && before.sum == after.sum {
			continue
		}
		verb := "edited"
		switch {
		case !had:
			verb = "added"
		case !has:
			verb = "deleted"
		}
		if had && !before.kept || has && !after.kept {
			named = append(named, fmt.Sprintf("%s %s, too large to read, so counted against the named test", verb, p))
			continue
		}
		if hit := namedChanges(p, liveCode(p, before.text), liveCode(p, after.text), isNamed); len(hit) > 0 {
			named = append(named, hit...)
			continue
		}
		switch {
		case namedDirs[path.Dir(p)]:
			named = append(named, fmt.Sprintf("%s %s, beside the named test", verb, p))
		case slices.Contains(guardConfigs, path.Base(p)):
			named = append(named, fmt.Sprintf("%s %s, which can change how the named test runs", verb, p))
		default:
			others = append(others, verb+" "+p)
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

// IsTestInput reports whether a change to the path, relative to the repository, is a change a snapshot watches: a test
// file, or one of guardConfigs. Under tack fix's best_of such a change does not qualify an attempt.
func IsTestInput(p string) bool {
	return isTestFile(p) || slices.Contains(guardConfigs, path.Base(filepath.ToSlash(p)))
}
