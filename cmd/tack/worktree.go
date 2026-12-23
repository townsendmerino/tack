package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/townsendmerino/tack/internal/trust"
)

// maxGitPointerBytes bounds the git metadata pointer files read by linkedWorktreeGit (.git, commondir, gitdir).
const maxGitPointerBytes = 4096

// linkedWorktreeGit inspects root for a linked git worktree (DESIGN §6.6). Because workspace content never grants
// permissions on its own, it returns commonDir and worktreeDir for the sandbox only when:
//  1. <root>/.git is a regular file naming a gitdir: outside <root>;
//  2. that worktree directory's regular commondir file resolves to commonDir, with worktreeDir a direct child of
//     <commonDir>/worktrees/<name>;
//  3. <worktreeDir>/gitdir (written in the parent repository by `git worktree add`) is a regular file pointing back to
//     <root>/.git as real paths;
//  4. commonDir and worktreeDir hold no unquotable characters and do not overlap tack's own state or config paths; and
//  5. the owner holds a current `tack trust` grant for root (or for commonDir's parent working tree when root itself has
//     no untrusted .tack/config.toml).
//
// When 1–3 hold (a real linked worktree) and 4 or 5 withholds the grant, note tells the owner why git cannot write to
// commonDir in the sandbox and what to run.
func linkedWorktreeGit(root string, st *trust.Store, tackPaths []string) (commonDir, worktreeDir, note string) {
	ws := realPath(root)
	dotGit := filepath.Join(ws, ".git")
	rawGitDir, ok := readRegularLine(dotGit)
	if !ok {
		return "", "", ""
	}
	target, ok := strings.CutPrefix(rawGitDir, "gitdir:")
	if !ok {
		return "", "", ""
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return "", "", ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(ws, target)
	}
	wtDir := realPath(target)
	if within(ws, wtDir) {
		return "", "", ""
	}
	if fi, err := os.Stat(wtDir); err != nil || !fi.IsDir() {
		return "", "", ""
	}

	rawCommon, ok := readRegularLine(filepath.Join(wtDir, "commondir"))
	if !ok || rawCommon == "" {
		return "", "", ""
	}
	cPath := rawCommon
	if !filepath.IsAbs(cPath) {
		cPath = filepath.Join(wtDir, cPath)
	}
	cDir := realPath(cPath)
	if fi, err := os.Stat(cDir); err != nil || !fi.IsDir() {
		return "", "", ""
	}
	worktreesRoot := realPath(filepath.Join(cDir, "worktrees"))
	wtName := filepath.Base(wtDir)
	if filepath.Dir(wtDir) != worktreesRoot || wtName == "." || wtName == ".." || wtName == "" {
		return "", "", ""
	}

	// Back-pointer check: the parent repository's own worktrees/<name>/gitdir must name this worktree's .git file.
	rawBack, ok := readRegularLine(filepath.Join(wtDir, "gitdir"))
	if !ok || rawBack == "" {
		return "", "", ""
	}
	back := rawBack
	if !filepath.IsAbs(back) {
		back = filepath.Join(wtDir, back)
	}
	if realPath(filepath.Dir(back)) != ws || filepath.Base(filepath.Clean(back)) != ".git" {
		return "", "", ""
	}

	if strings.ContainsAny(cDir, "\"\n\r\x00") || strings.ContainsAny(wtDir, "\"\n\r\x00") {
		return "", "", "linked git worktree metadata path holds a quote or control character the sandbox profile cannot accept"
	}
	for _, tp := range tackPaths {
		if tp == "" {
			continue
		}
		t := resolveAncestors(tp)
		if within(cDir, t) || within(t, cDir) {
			return "", "", "linked git worktree's common .git directory " + cDir + " overlaps tack's own path " + t +
				", so git commands in bash cannot read or write the parent .git directory in the sandbox"
		}
	}

	// If the worktree itself carries a .tack/config.toml (valid or broken), that worktree must hold a matching grant.
	_, wtDigest, wtErr := trust.ReadRepo(ws)
	if wtErr != nil || (wtDigest != "" && !st.Trusted(ws)) {
		return "", "", "linked git worktree's " + trust.ConfigPath +
			" is not trusted, so git commands in bash cannot read or write the parent .git directory in the sandbox; run: tack trust " + ws
	}
	if st.Trusted(ws) {
		return cDir, wtDir, ""
	}
	trustTarget := ws
	if strings.EqualFold(filepath.Base(cDir), ".git") {
		parent := filepath.Dir(cDir)
		if st.Trusted(parent) {
			return cDir, wtDir, ""
		}
		trustTarget = parent
	}
	if _, d, err := trust.ReadRepo(trustTarget); err == nil && d == "" {
		return "", "", "linked git worktree's parent .git is untrusted (git commands in bash cannot read or write it in the sandbox); run: tack trust " + trustTarget + " -yes none"
	}
	return "", "", "linked git worktree's parent repository is untrusted (git commands in bash cannot read or write its .git directory in the sandbox); run: tack trust " + trustTarget
}

// readRegularLine reads the single trimmed line of path only when Lstat shows a regular file (never a symlink or
// directory) within maxGitPointerBytes.
func readRegularLine(path string) (string, bool) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxGitPointerBytes {
		return "", false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	line, rest, _ := strings.Cut(strings.TrimRight(string(b), "\r\n"), "\n")
	if strings.TrimSpace(rest) != "" {
		return "", false
	}
	return strings.TrimSpace(line), true
}

// resolveAncestors resolves p through its deepest existing ancestor's symlinks, so a state directory not yet created
// still compares as a real path.
func resolveAncestors(p string) string {
	p = filepath.Clean(p)
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	var rest []string
	for d := p; ; d = filepath.Dir(d) {
		if r, err := filepath.EvalSymlinks(d); err == nil {
			for _, seg := range slices.Backward(rest) {
				r = filepath.Join(r, seg)
			}
			return r
		}
		if filepath.Dir(d) == d {
			return p
		}
		rest = append(rest, filepath.Base(d))
	}
}
