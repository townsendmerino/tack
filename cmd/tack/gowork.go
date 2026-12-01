package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// goWorkEnv decides the GOWORK that tack's sandboxed commands get in the workspace at root. Go uses the first go.work it
// finds from a command's directory upward, reads that file, and loads every module its use lines name and every local
// directory its replace lines point at, so a go.work naming a sibling checkout (../aikit), or one above the workspace
// (~/tmcode/go.work for ~/tmcode/ken), makes every build read outside the workspace, which the sandbox refuses.
//
// The sandbox is never widened for it: go.work is a file in or above the workspace, and content never grants anything
// (CLAUDE.md, "Rules the product never breaks"). When the go.work file and every directory it names are already
// readable, inside root or under one of read (the owner's own [sandbox] read), for every go.work a command in the
// workspace may use (goWorkFiles: the nearest at or above root, and each one in a subdirectory), it returns "" and Go's
// own choice stands.
// Otherwise it returns "GOWORK=off", so builds use the workspace's go.mod and its pinned versions, as CI builds them,
// and a note for the owner naming the first path left out and the [sandbox] read entry that would let builds use it. A
// go.work that cannot be read is treated the same way. root and read are compared as real paths.
func goWorkEnv(root string, read []string) (env, note string) {
	root = realPath(root)
	readable := func(p string) bool {
		if within(root, p) {
			return true
		}
		for _, d := range read {
			if within(realPath(d), p) {
				return true
			}
		}
		return false
	}
	for _, path := range goWorkFiles(root) {
		if why, grant := goWorkBlocked(path, readable); why != "" {
			if grant == "" {
				return "GOWORK=off", "go.work at " + path + " " + why + ", so tack's commands build with GOWORK=off"
			}
			return "GOWORK=off", "go.work at " + path + " " + why + ", which the sandbox cannot read, so tack's commands " +
				"build with GOWORK=off: the workspace's go.mod and its pinned versions, as CI builds it. To build with the " +
				"go.work instead, add " + grant + " to [sandbox] read in config.toml."
		}
	}
	return "", ""
}

// goWorkBlocked says why the go.work at path cannot be used in the sandbox and which directory granting would allow it,
// or "" when it can: the file itself and every directory it names must be readable.
func goWorkBlocked(path string, readable func(string) bool) (why, grant string) {
	dir := filepath.Dir(path)
	if !readable(path) {
		return "is outside the workspace", dir
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "could not be read (" + err.Error() + ")", ""
	}
	for _, u := range goWorkDirs(string(b)) {
		p := u
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if p = realPath(p); !readable(p) {
			return "names " + u, p
		}
	}
	return "", ""
}

// goWorkFiles is every go.work a command in the workspace at root may use: the nearest at or above root, for commands
// run at the root, and each one below root, since Go looks from a command's own directory upward and a command may run
// in a subdirectory. GOWORK=off turns them all off at once. The walk skips .git, hidden directories, vendor and
// node_modules, which hold no go.work a build of the workspace uses.
func goWorkFiles(root string) []string {
	var out []string
	if p, ok := findGoWork(root); ok {
		out = append(out, p)
	}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a directory that cannot be listed holds nothing a build here could read either
		}
		if d.IsDir() {
			if n := d.Name(); p != root && (strings.HasPrefix(n, ".") || n == "vendor" || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.work" && filepath.Dir(p) != root {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// realPath is p cleaned, with its symlinks resolved when it exists (macOS's /var is /private/var), as the sandbox,
// which matches real paths, sees it.
func realPath(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// findGoWork is the go.work Go would use for a command run in root: root's own, else the nearest above it.
func findGoWork(root string) (string, bool) {
	for d := filepath.Clean(root); ; d = filepath.Dir(d) {
		p := filepath.Join(d, "go.work")
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, true
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// goWorkDirs is the directories a go.work makes Go read, as written: each use directive's ("use dir", "use ( … )") and
// each replace directive's local target ("replace m => ../local", single or in a block), a replacement that is a path
// rather than a module version. Comments are dropped outside quoted paths, and quoted paths are unquoted.
func goWorkDirs(text string) []string {
	var out []string
	block := ""
	for line := range strings.SplitSeq(text, "\n") {
		f := workFields(line)
		if len(f) == 0 {
			continue
		}
		if block != "" {
			if f[0] == ")" {
				block = ""
				continue
			}
			f = append([]string{block}, f...)
		} else if len(f) == 2 && f[1] == "(" {
			block = f[0]
			continue
		}
		switch f[0] {
		case "use":
			if len(f) >= 2 {
				out = append(out, f[1])
			}
		case "replace":
			for i, w := range f {
				// "=> path" with no version after it, and a path Go reads from disk: ./, ../ or absolute.
				if w == "=>" && i+1 < len(f) && len(f) == i+2 && isLocalPath(f[i+1]) {
					out = append(out, f[i+1])
				}
			}
		}
	}
	return out
}

// workFields splits a go.work line into words: spaces and tabs separate them, a quoted string is one word (unquoted),
// and // outside a quoted string ends the line.
func workFields(line string) []string {
	var out []string
	for i := 0; i < len(line); {
		switch c := line[i]; {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case strings.HasPrefix(line[i:], "//"):
			return out
		case c == '"' || c == '`':
			end := strings.IndexByte(line[i+1:], c)
			if end < 0 {
				return append(out, line[i+1:])
			}
			w := line[i : i+end+2]
			if u, err := strconv.Unquote(w); err == nil {
				w = u
			} else {
				w = w[1 : len(w)-1]
			}
			out = append(out, w)
			i += end + 2
		default:
			j := i
			for j < len(line) && line[j] != ' ' && line[j] != '\t' && line[j] != '\r' && !strings.HasPrefix(line[j:], "//") {
				j++
			}
			out = append(out, line[i:j])
			i = j
		}
	}
	return out
}

func isLocalPath(p string) bool {
	return p == "." || p == ".." || strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") || filepath.IsAbs(p)
}
