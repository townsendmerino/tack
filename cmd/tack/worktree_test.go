package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/trust"
)

func makeRepoWithWorktree(t *testing.T) (mainRepo, wt string) {
	t.Helper()
	top := t.TempDir() // unresolved on macOS (/var -> /private/var) to exercise symlink canonicalization
	mainRepo = filepath.Join(top, "main")
	wt = filepath.Join(top, "wt")
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "a.go"},
		{"commit", "-q", "-m", "init"},
		{"worktree", "add", "-q", "-b", "feat", wt},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = mainRepo
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return mainRepo, wt
}

func TestLinkedWorktreeGitVerification(t *testing.T) {
	mainRepo, wt := makeRepoWithWorktree(t)
	st := trust.Open(t.TempDir())
	elsewhere := filepath.Join(t.TempDir(), "state")

	// Normal repo (.git directory): nothing needed.
	if c, w, note := linkedWorktreeGit(mainRepo, st, []string{elsewhere}); c != "" || w != "" || note != "" {
		t.Fatalf("normal repo: common=%q wt=%q note=%q", c, w, note)
	}

	// Linked worktree before tack trust: refused with a note naming tack trust -yes none on the parent repository,
	// explaining that git in bash cannot read or write the parent .git directory.
	if c, w, note := linkedWorktreeGit(wt, st, []string{elsewhere}); c != "" || w != "" ||
		!strings.Contains(note, "tack trust -yes none "+realPath(mainRepo)) || !strings.Contains(note, "cannot read or write") {
		t.Fatalf("untrusted worktree: common=%q wt=%q note=%q", c, w, note)
	}

	// Trusting the parent repository authorizes its linked worktrees whose back-pointer matches.
	if err := st.Trust(mainRepo, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	wantCommon := filepath.Join(realPath(mainRepo), ".git")
	wantWT := filepath.Join(wantCommon, "worktrees", "wt")
	if c, w, note := linkedWorktreeGit(wt, st, []string{elsewhere}); c != wantCommon || w != wantWT || note != "" {
		t.Fatalf("parent trusted: common=%q wt=%q note=%q; want %q, %q, empty", c, w, note, wantCommon, wantWT)
	}

	// Adding an untrusted .tack/config.toml inside the linked worktree suspends the grant until that worktree is trusted.
	if err := os.MkdirAll(filepath.Join(wt, ".tack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, ".tack", "config.toml"), []byte("[commands]\nenv = [\"CI\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, w, note := linkedWorktreeGit(wt, st, []string{elsewhere}); c != "" || w != "" || !strings.Contains(note, "tack trust "+realPath(wt)) {
		t.Fatalf("worktree with untrusted .tack/config.toml: common=%q wt=%q note=%q", c, w, note)
	}
	_, digest, err := trust.ReadRepo(wt)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Trust(wt, digest, time.Now()); err != nil {
		t.Fatal(err)
	}
	if c, w, note := linkedWorktreeGit(wt, st, []string{elsewhere}); c != wantCommon || w != wantWT || note != "" {
		t.Fatalf("worktree config trusted: common=%q wt=%q note=%q", c, w, note)
	}

	// A spoofed checkout whose .git points at a trusted repo's real worktree entry fails the back-pointer check.
	spoof := t.TempDir()
	if err := os.WriteFile(filepath.Join(spoof, ".git"), []byte("gitdir: "+wantWT+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.Trust(spoof, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if c, w, _ := linkedWorktreeGit(spoof, st, []string{elsewhere}); c != "" || w != "" {
		t.Fatalf("spoofed .git pointing at another worktree was accepted: %q %q", c, w)
	}

	// A symlinked .git file in the worktree is refused even when trusted.
	gitFile := filepath.Join(wt, ".git")
	moved := filepath.Join(t.TempDir(), "dotgit")
	b, err := os.ReadFile(gitFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moved, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gitFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, gitFile); err != nil {
		t.Fatal(err)
	}
	if c, w, _ := linkedWorktreeGit(wt, st, []string{elsewhere}); c != "" || w != "" {
		t.Fatalf("symlinked .git was accepted: %q %q", c, w)
	}
	_ = os.Remove(gitFile)
	_ = os.WriteFile(gitFile, b, 0o644)

	// A tack state/config path overlapping the common .git directory refuses the grant.
	if c, w, note := linkedWorktreeGit(wt, st, []string{filepath.Dir(realPath(mainRepo))}); c != "" || w != "" || !strings.Contains(note, "overlaps") {
		t.Fatalf("overlapping tack path was accepted: common=%q wt=%q note=%q", c, w, note)
	}
}
