package loop

import (
	"fmt"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/tools"
)

// Death notes (Config.DeathNotes; docs/tasks/task-loop-lessons-from-codeaf-2026-12.md, L7) say why a bash command died,
// after its own output. They are text in the result and change no permission, mode or budget. Each is one line in
// resultNotes' form, so StripNotes removes it.
//
// There is no note for a command killed for memory: the shell learns only the signal that ended a program, and macOS
// gives the same one for that as for any kill.

// failedNoteAt is which failure of one command line, with no file changed in between, gets the note. The note is given
// at that count alone, so a run of failures says it once.
const failedNoteAt = 3

// deathNotes is one turn's record for the notes. The zero value with a workspace is ready.
type deathNotes struct {
	ws    *tools.Workspace
	fails map[string]failStreak // by the command line as the parser reads it
}

// failStreak is one command line's failures in a row with no file changed between them: how many, where its programs
// ran, and the workspace's fingerprint as the last one left it.
type failStreak struct {
	n           int
	where, tree string
}

// before is called as a bash call is about to run: the workspace's fingerprint when its line has already failed, which
// after compares with the one that failure left, and "" otherwise. So the tree is walked only around failures, and what
// a command writes while it fails is not a change between two runs of it.
func (d *deathNotes) before(command string) string {
	if d.ws == nil || d.fails[perms.Canonical(command)].n == 0 {
		return ""
	}
	tree, _ := d.ws.Fingerprint()
	return tree
}

// after is called with what the call returned, and with before's answer for it: the notes for its result, "" for none.
func (d *deathNotes) after(command, before string, ran tools.Result) string {
	note := ""
	// Stalled: it printed nothing for most of its time limit.
	if ran.TimedOut > 0 && 2*ran.Quiet > ran.TimedOut {
		note = fmt.Sprintf("%sstalled: the command printed nothing for the last %s of its %s timeout, so a longer timeout alone "+
			"is unlikely to help, unless it holds its output until it ends (go test without -v, a pipe into tail, a redirect). Else look for what it waits on (a server, a lock, a loop that never ends), or run a smaller part of it.]",
			noteOpen, ran.Quiet.Round(time.Second), ran.TimedOut)
	}
	key := perms.Canonical(command)
	if !ran.IsError || d.ws == nil {
		delete(d.fails, key)
		return note
	}
	tree, ok := d.ws.Fingerprint()
	if !ok { // too large to say that nothing changed, so it is never said
		return note
	}
	var dirs []string
	for _, r := range ran.Ran {
		dirs = append(dirs, r.Dir)
	}
	f := failStreak{n: 1, where: strings.Join(dirs, "\n"), tree: tree}
	if last := d.fails[key]; last.n > 0 && before == last.tree && f.where == last.where {
		f.n = last.n + 1
	}
	if d.fails == nil {
		d.fails = map[string]failStreak{}
	}
	d.fails[key] = f
	if f.n == failedNoteAt {
		note += fmt.Sprintf("%sthis command has now failed %d times in this turn with no file changed in between (ignored "+
			"files and dependency folders aside). Run unchanged, it is likely to fail the same way again: change something first, or find out why.]",
			noteOpen, f.n)
	}
	return note
}
