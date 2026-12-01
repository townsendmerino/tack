package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// goWorkEnv is the session's view of go.work, for the owner's note at its first turn: the decision goWorkEnvAt makes
// for a command at the workspace root, where commands start, inheriting gowork (tack's $GOWORK as commands get it). env is "GOWORK=off" when that command gets it, with note
// saying why and how to let builds use the go.work; both are "" when Go's own choice stands there. Callers take note
// whatever env is: the contract is that a non-empty note is shown, and today it is set exactly when env is.
func goWorkEnv(root string, read []string, gowork string) (env, note string) {
	return goWorkEnvAt(root, root, read, gowork)
}

// goWorkEnvAt decides the GOWORK a sandboxed command gets when it starts in dir, in the workspace at root, by Go's rule
// minus `go env -w` (a GOWORK set in Go's GOENV file is not read, a known limit, DESIGN §6.6): Go uses $GOWORK when it
// is set (gowork, the value the command will see; "off" uses none, "auto" is the default, and a relative path is an
// error Go reports itself, so it is left alone), and otherwise the first go.work it finds walking up from the
// command's directory. It reads that file and loads every module its use lines
// name and every local directory its replace lines point at; a go.work outside the workspace, or naming a directory the
// sandbox cannot read, would make the build fail on a refused read.
//
// The sandbox is never widened for it: go.work is a file in or above the workspace, and content never grants anything
// (CLAUDE.md, "Rules the product never breaks"). When that one go.work and every directory it names are already
// readable, inside root or under one of read (the owner's own [sandbox] read), it returns "" and Go's choice stands.
// Otherwise it returns "GOWORK=off" for this command alone, so its builds use the module's go.mod and its pinned
// versions, as CI builds them, and a note naming the path left out and the [sandbox] read entry that would let builds
// use it. It decides from the directory the command starts in and the GOWORK it starts with: a command that changes
// either partway (cd sub && go build, export GOWORK=...) is not seen, a known limit (DESIGN §6.6); the shell is not
// parsed for it. root, read and dir are compared as real paths.
func goWorkEnvAt(dir, root string, read []string, gowork string) (env, note string) {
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
	if gowork == "auto" { // Go's own spelling of the default: look up from the directory
		gowork = ""
	}
	var path string
	switch {
	case gowork == "off", gowork != "" && !filepath.IsAbs(gowork):
		return "", ""
	case gowork != "":
		path = gowork
	default:
		p, ok := findGoWork(realPath(dir))
		if !ok {
			return "", ""
		}
		path = p
	}
	why, grant := goWorkBlocked(realPath(path), readable)
	switch {
	case why == "":
		return "", ""
	case grant == "":
		return "GOWORK=off", "go.work at " + path + " " + why + ", so tack's commands build with GOWORK=off"
	}
	return "GOWORK=off", "go.work at " + path + " " + why + ", which the sandbox cannot read, so tack's commands build " +
		"with GOWORK=off: the module's go.mod and its pinned versions, as CI builds it. To build with the go.work " +
		"instead, add " + grant + " to [sandbox] read in config.toml."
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
