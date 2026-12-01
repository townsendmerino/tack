package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// goWorkEnv decides the GOWORK that tack's sandboxed commands get in the workspace at root. Go uses the first go.work
// it finds from a command's directory upward, and builds every module its use lines name, so a go.work naming a
// sibling checkout (../aikit) makes every build in the workspace read that directory, which the sandbox refuses.
//
// The sandbox is never widened for it: go.work is a file in or above the workspace, and content never grants anything
// (CLAUDE.md, "Rules the product never breaks"). When every directory the go.work names is already readable, inside
// root or under one of read (the owner's own [sandbox] read), it returns "" and Go's own choice stands. Otherwise it
// returns "GOWORK=off", so builds use the workspace's go.mod and its pinned versions, as CI builds it, and a note for the
// owner naming the first directory left out and how to let the sandbox read it. A go.work that cannot be read or parsed
// is treated the same way: off, with a note.
func goWorkEnv(root string, read []string) (env, note string) {
	path, ok := findGoWork(root)
	if !ok {
		return "", ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "GOWORK=off", "go.work at " + path + " could not be read (" + err.Error() + "), so tack's commands build with GOWORK=off"
	}
	dir := filepath.Dir(path)
	for _, u := range goWorkUses(string(b)) {
		p := u
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		p = filepath.Clean(p)
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		if within(root, p) || withinAny(read, p) {
			continue
		}
		return "GOWORK=off", "go.work at " + path + " uses " + u + ", which the sandbox cannot read, so tack's commands " +
			"build with GOWORK=off: the workspace's go.mod and its pinned versions, as CI builds it. To build against " +
			p + " instead, add it to [sandbox] read in config.toml."
	}
	return "", ""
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

// goWorkUses is the directories a go.work's use directives name, as written: "use dir" and the block form "use ( … )",
// with // comments dropped and quoted paths unquoted.
func goWorkUses(text string) []string {
	var out []string
	block := false
	for line := range strings.SplitSeq(text, "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case block && line == ")":
			block = false
		case block:
			out = append(out, unquote(line))
		case line == "use (" || line == "use(":
			block = true
		case strings.HasPrefix(line, "use "):
			out = append(out, unquote(strings.TrimSpace(strings.TrimPrefix(line, "use "))))
		}
	}
	return out
}

func unquote(s string) string {
	if u, err := strconv.Unquote(s); err == nil {
		return u
	}
	return s
}

func withinAny(dirs []string, p string) bool {
	for _, d := range dirs {
		if within(filepath.Clean(d), p) {
			return true
		}
	}
	return false
}
