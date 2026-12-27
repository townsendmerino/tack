package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWalkSkipsClaudeWorktreesAndInfoExcludeUnlessExplicitlyTargeted: grep, glob and @ completion skip
// .claude/worktrees (linked agent worktrees inside the repository) and honor .git/info/exclude at the root, while still
// allowing an explicit path or pattern inside .claude/worktrees to be inspected.
func TestWalkSkipsClaudeWorktreesAndInfoExcludeUnlessExplicitlyTargeted(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustWrite := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(".git/info/exclude", "scratch/\n")
	mustWrite("internal/lz4/encode.go", "package lz4\n// target_needle_token\n")
	mustWrite(".claude/settings.json", "{}\n")
	mustWrite(".claude/worktrees/w1/.git", "gitdir: /elsewhere/.git/worktrees/w1\n")
	mustWrite(".claude/worktrees/w1/docs/notes.md", "target_needle_token in sibling worktree\n")
	mustWrite("scratch/local.txt", "target_needle_token in git/info/exclude\n")

	ws, err := NewWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 1. Default root grep finds internal/lz4/encode.go and ignores both .claude/worktrees and .git/info/exclude.
	gRes, err := (grepTool{}).Run(ctx, ws, json.RawMessage(`{"pattern":"target_needle_token"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gRes.Text, "internal/lz4/encode.go") {
		t.Fatalf("grep missed workspace file: %s", gRes.Text)
	}
	if strings.Contains(gRes.Text, ".claude/worktrees") || strings.Contains(gRes.Text, "scratch/local.txt") {
		t.Fatalf("grep leaked worktree or info/exclude match:\n%s", gRes.Text)
	}

	// 2. Default glob skips .claude/worktrees and .git/info/exclude while keeping .claude/settings.json.
	glRes, err := (globTool{}).Run(ctx, ws, json.RawMessage(`{"pattern":"**/*"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(glRes.Text, "internal/lz4/encode.go") || !strings.Contains(glRes.Text, ".claude/settings.json") {
		t.Fatalf("glob missed expected files:\n%s", glRes.Text)
	}
	if strings.Contains(glRes.Text, ".claude/worktrees") || strings.Contains(glRes.Text, "scratch/local.txt") {
		t.Fatalf("glob leaked worktree or info/exclude path:\n%s", glRes.Text)
	}

	// 3. @ completion omits .claude/worktrees and .git/info/exclude.
	comp := NewCompleter(ws)
	if got, err := comp.Complete("notes.md", 20); err != nil || len(got) != 0 {
		t.Fatalf("Completer offered .claude/worktrees file: %+v, err=%v", got, err)
	}
	if got, err := comp.Complete("local.txt", 20); err != nil || len(got) != 0 {
		t.Fatalf("Completer offered .git/info/exclude file: %+v, err=%v", got, err)
	}

	// 4. Explicitly targeting .claude/worktrees/w1 still inspects it.
	gExplicit, err := (grepTool{}).Run(ctx, ws, json.RawMessage(`{"pattern":"target_needle_token","path":".claude/worktrees/w1"}`))
	if err != nil || !strings.Contains(gExplicit.Text, ".claude/worktrees/w1/docs/notes.md") {
		t.Fatalf("explicit grep inside .claude/worktrees failed: %+v, err=%v", gExplicit, err)
	}
	glExplicit, err := (globTool{}).Run(ctx, ws, json.RawMessage(`{"pattern":".claude/worktrees/w1/**/*.md"}`))
	if err != nil || !strings.Contains(glExplicit.Text, ".claude/worktrees/w1/docs/notes.md") {
		t.Fatalf("explicit glob inside .claude/worktrees failed: %+v, err=%v", glExplicit, err)
	}
}
