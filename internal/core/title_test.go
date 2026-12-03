package core

import (
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/window"
)

// TestTitleOf: the title is the first line the user typed, whichever notes prompt put around it.
func TestTitleOf(t *testing.T) {
	long := strings.Repeat("é", titleRunes+1)
	cases := []struct{ name, msg, want string }{
		{"the task alone", "Fix the bug.\nIt is in a.go.", "Fix the bug."},
		{"blank lines and spaces", "\n  \n  Fix\tthe   bug. \n", "Fix the bug."},
		{"head, then task", "Project notes from CLAUDE.md, for reference:\n\n# x\n\nTask: not this\n\nTask: Fix the bug.", "Fix the bug."},
		{"whole file beside the index, then task", "Project instructions, from CLAUDE.md:\n\n# x\n\nKnowledge pages in .agents/knowledge/\n\nTask: Fix the bug.", "Fix the bug."},
		{"index, then task", "Knowledge pages in .agents/knowledge/:\n- a\n\nTask: Fix the bug.", "Fix the bug."},
		{"map, then task, then the whole file", window.RepoMapTitle + "\na.go: A\n\nTask: Fix the bug.\n\nProject instructions, from CLAUDE.md:\n\n# x\n\nTask: not this", "Fix the bug."},
		{"injected code, then task", "Code that may be relevant to the task, found by searching the repository for it:\nx\n\nTask: Fix the bug.", "Fix the bug."},
		{"task, then the whole file", "Fix the bug.\n\nProject instructions, from CLAUDE.md:\n\n# x", "Fix the bug."},
		{"a typed Task: line", "Fix the bug.\n\nTask: and this", "Fix the bug."},
		{"long", long, long[:(titleRunes-1)*len("é")] + "…"},
		{"nothing", " \n", ""},
	}
	for _, c := range cases {
		if got := titleOf(proto.UserMessage{Content: []proto.ContentBlock{proto.Text(c.msg)}}); got != c.want {
			t.Errorf("%s: %q; want %q", c.name, got, c.want)
		}
	}
}
