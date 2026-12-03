package core

import (
	"strings"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/window"
)

// titleRunes is the longest title session/list gives, in runes; a client cuts it further to fit its row.
const titleRunes = 120

// noteOpens are what a session's first message opens with when prompt puts notes before the task.
var noteOpens = []string{"Project notes from ", "Project instructions, from ", "Knowledge pages in ", window.RepoMapTitle,
	"Code that may be relevant to the task, "}

// titleOf is a session's title from its first user.message: the first line of what the user typed that has text, its
// spaces collapsed, cut to titleRunes.
func titleOf(m proto.UserMessage) string {
	var b strings.Builder
	for _, c := range m.Content {
		b.WriteString(c.Text)
	}
	for l := range strings.SplitSeq(typedPart(b.String()), "\n") {
		if l = strings.Join(strings.Fields(l), " "); l == "" {
			continue
		}
		if r := []rune(l); len(r) > titleRunes {
			return string(r[:titleRunes-1]) + "…"
		}
		return l
	}
	return ""
}

// typedPart is what the user typed in msg, a session's first message as prompt assembles it: the task alone, the task and
// then the instruction file, or notes and then the task. It is for a title, not for anything that must be exact: a file or
// a task that itself holds one of the joining lines is cut at the wrong one.
func typedPart(msg string) string {
	msg, _, _ = strings.Cut(msg, "\n\nProject instructions, from ") // a whole file after the task
	for _, open := range noteOpens {
		if strings.HasPrefix(msg, open) {
			if i := strings.LastIndex(msg, window.MessageTask); i >= 0 {
				return msg[i+len(window.MessageTask):]
			}
		}
	}
	return msg
}
