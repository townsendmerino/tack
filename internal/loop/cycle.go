package loop

import (
	"slices"

	"github.com/townsendmerino/tack/internal/tools"
)

// The stop rule for short cycles (Config.StopCycles; docs/tasks/task-loop-lessons-from-codeaf-2026-12.md, L5). A cycle
// is a sequence of minCyclePeriod to maxCyclePeriod calls that comes back with every call answered as it was the time
// before, by RepeatGuard's measure (CallKey, RepeatResult). It holds at least two
// different calls: one call over and over, whatever it answers, is left to RepeatGuard.
// A call that changed a file ends whatever was building up (changedAFile).
const (
	minCyclePeriod = 2
	maxCyclePeriod = 4
	// CycleRounds is how many times in a row the sequence must have run to end the turn. Twice can be a deliberate second
	// look; the third time has the same answers as a check that already showed nothing new.
	CycleRounds = 3
)

// cycleGuard is one turn's recent calls. The zero value is ready.
type cycleGuard struct{ recent []cycleCall }

type cycleCall struct{ key, result string }

// observe records one call's result and returns the period of the cycle it completes, 0 for none.
func (g *cycleGuard) observe(key, result string) int {
	g.recent = append(g.recent, cycleCall{key, result})
	if n := len(g.recent) - maxCyclePeriod*CycleRounds; n > 0 {
		g.recent = slices.Delete(g.recent, 0, n)
	}
	for p := minCyclePeriod; p <= maxCyclePeriod; p++ {
		if len(g.recent) < p*CycleRounds {
			break
		}
		last := g.recent[len(g.recent)-p*CycleRounds:]
		if slices.Equal(last[p:], last[:len(last)-p]) && slices.ContainsFunc(last[1:p], func(c cycleCall) bool { return c.key != last[0].key }) {
			return p
		}
	}
	return 0
}

// reset forgets the recent calls: after a change to a file, the same calls are a new look at it.
func (g *cycleGuard) reset() { g.recent = nil }

// changedAFile reports whether a call changed a file, as far as its own result says: an edit or a write that succeeded,
// or a command with a redirection into a file. A program that rewrites a file itself (sed -i) is not seen.
func changedAFile(tool string, ran tools.Result) bool {
	switch tool {
	case "edit", "write":
		return ran.State != "" && !ran.IsError
	}
	return len(ran.Wrote) > 0
}
