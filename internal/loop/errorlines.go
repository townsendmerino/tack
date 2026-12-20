package loop

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Keeping error lines in a cut result (Config.KeepErrorLines; docs/tasks/task-loop-lessons-from-codeaf-2026-12.md, L4).

// errorLineShare bounds what the kept lines take: with the markers between them, at most 1/errorLineShare of the cut's
// limit. The head and tail get the rest.
const errorLineShare = 4

// rustPanic opens a Rust panic, whose message is on the lines under it.
const rustPanic = ` panicked at `

// rustMessageLines bounds a Rust panic's message, for one with no line of rustMessageEnd after it.
const rustMessageLines = 20

// errorLine matches a line that reads as an error in what tack's own verification commands print. The list is fixed; a
// new form is added here and to TestErrorLinePatterns. Two more forms count only by where they are (errorLines).
var errorLine = regexp.MustCompile(strings.Join([]string{
	`^\s*--- FAIL:`,              // go test: a test
	`^FAIL(\s|$)`,                // go test: a package
	`^\s*panic:`,                 // go test, and a program
	`^(vet: )?[^\s:]+:\d+:\d+: `, // go build and go vet: file:line:col
	`^FAILED `,                   // pytest: the summary
	`^ERROR `,                    // pytest: the summary
	`^E(\s|$)`,                   // pytest: the assertion
	`^error(\[\w+\])?:`,          // cargo
	rustPanic,                    // cargo test
	`^test .* FAILED$`,           // cargo test
	`^npm (ERR!|error)( |$)`,     // npm
}, "|"))

var (
	goTestFail    = regexp.MustCompile(`^\s*--- FAIL:`)
	goTestMessage = regexp.MustCompile(`^\s+[^\s:]+\.go:\d+: `) // what t.Error and t.Log print under their test
	cargoLocation = regexp.MustCompile(`^\s+--> `)              // the line under a cargo error
	// what follows a panic's message, in cargo test and in a Rust program
	rustMessageEnd = regexp.MustCompile(`^($|note: |stack backtrace:|thread '|---- |failures:|test \S+ \.\.\. |test result: )`)
)

// errorLines marks which of lines, each without its newline, read as errors: those errorLine matches, the line naming
// the place under a cargo error, and a go test message in an indented block that holds or touches a "--- FAIL:" line,
// so a failing test's assertion is kept and a passing test's log is not. A message of several lines is marked whole, and
// cont marks each line that carries on the message of the line above it: under a go test message the lines indented
// further than its first, under a Rust panic the lines up to rustMessageEnd.
func errorLines(lines []string) (marks, cont []bool) {
	marks, cont = make([]bool, len(lines)), make([]bool, len(lines))
	for i, l := range lines {
		marks[i] = errorLine.MatchString(l) || i > 0 && cargoLocation.MatchString(l) && strings.HasPrefix(lines[i-1], "error")
	}
	indent := func(i int) int { return len(lines[i]) - len(strings.TrimLeft(lines[i], " \t")) }
	for a := 0; a < len(lines); a++ {
		if indent(a) == 0 {
			continue
		}
		b := a
		for b < len(lines) && indent(b) > 0 {
			b++
		}
		if a > 0 && goTestFail.MatchString(lines[a-1]) || b < len(lines) && goTestFail.MatchString(lines[b]) ||
			slices.ContainsFunc(lines[a:b], goTestFail.MatchString) {
			for i := a; i < b; i++ {
				if !goTestMessage.MatchString(lines[i]) {
					continue
				}
				marks[i] = true
				for first := i; i+1 < b && indent(i+1) > indent(first); i++ {
					marks[i+1], cont[i+1] = true, true
				}
			}
		}
		a = b - 1
	}
	for i := 0; i < len(lines); i++ {
		if cont[i] || !strings.Contains(lines[i], rustPanic) {
			continue
		}
		for end := min(len(lines), i+1+rustMessageLines); i+1 < end && !rustMessageEnd.MatchString(lines[i+1]); i++ {
			marks[i+1], cont[i+1] = true, true
		}
	}
	return marks, cont
}

// lineSpan is a line's place in a text, its newline included.
type lineSpan struct{ start, end int }

// message is the lines of one error, lines[first:end]: a marked line and those that carry it on.
type message struct{ first, end int }

// keepErrorLines cuts text, longer than limit, to at most limit bytes, every marker counted: a head and a tail
// (lineCut) and, between them, the omitted lines that read as errors, in their order, each whole. A message is kept
// once however often it comes. The first line of every message is taken before the lines under any, and a message the
// share has no room to finish keeps its opening lines. Each gap says how much it left out, and the first also carries
// detail, told the bytes and lines left out in all. ok is false when the cut the caller makes otherwise (wholeCut of
// limit*3/4 and limit/4) omits no error line, or when the error lines that fit would show nothing that cut does not: the
// caller then makes that cut.
func keepErrorLines(text string, limit int, detail func(omitted, omittedLines int) string) (cut string, ok bool) {
	var spans []lineSpan
	var lines []string
	for start := 0; start < len(text); {
		end := len(text)
		if i := strings.IndexByte(text[start:], '\n'); i >= 0 {
			end = start + i + 1
		}
		spans = append(spans, lineSpan{start, end})
		lines = append(lines, strings.TrimRight(text[start:end], "\r\n"))
		start = end
	}
	marks, cont := errorLines(lines)
	head0, tail0 := wholeCut(text, limit*3/4, limit/4)
	omitted := func(i int) bool {
		return marks[i] && spans[i].end > len(head0) && spans[i].start < len(text)-len(tail0)
	}
	found := false
	for i := range spans {
		found = found || omitted(i)
	}
	if !found {
		return "", false
	}

	short := func(n, l int) string { return fmt.Sprintf("[… %d bytes (%d lines) omitted …]\n", n, l) }
	first := func(n, l, all, allLines int) string {
		return fmt.Sprintf("[… %d bytes (%d lines) omitted%s …]\n", n, l, detail(all, allLines))
	}
	// The longest each marker can be, since no count in one exceeds the text's own; most also has the newline that goes
	// before a marker after part of a line.
	most := len(first(len(text), len(lines), len(text), len(lines))) + 1
	mostShort := len(short(len(text), len(lines)))
	share := limit / errorLineShare
	small := limit - share - most
	if small <= 0 {
		return "", false
	}

	var messages []message
	of := make([]int, len(lines)) // the message a marked line belongs to
	for i := range lines {
		if !marks[i] {
			continue
		}
		if !cont[i] {
			messages = append(messages, message{first: i})
		}
		of[i] = len(messages) - 1
		messages[of[i]].end = i + 1
	}
	key := func(i int) string {
		m := messages[of[i]]
		return strings.Join(lines[m.first:m.end], "\n")
	}
	// within says a head ending at headEnd or a tail starting at tailStart shows line i whole.
	within := func(i, headEnd, tailStart int) bool { return spans[i].end <= headEnd || spans[i].start >= tailStart }
	// visible is the messages such a head and tail show whole.
	visible := func(headEnd, tailStart int) map[string]bool {
		seen := map[string]bool{}
		for _, m := range messages {
			whole := true
			for i := m.first; i < m.end; i++ {
				whole = whole && within(i, headEnd, tailStart)
			}
			if whole {
				seen[key(m.first)] = true
			}
		}
		return seen
	}
	// A line that reads as an error and fits the share is not divided by the head or tail, so it can be kept whole.
	indivisible := func(at int) bool {
		i, _ := slices.BinarySearchFunc(spans, at, func(s lineSpan, at int) int { return cmp.Compare(s.end, at+1) })
		return i < len(spans) && marks[i] && spans[i].end-spans[i].start <= share // a tail can be nothing
	}

	// Which lines fit is decided against the smallest head and tail they can leave, so a larger one only shows more.
	headEnd, tailStart := lineCut(text, small*3/4, small/4, indivisible)
	seen := visible(headEnd, tailStart)
	// between says the head and tail show none of line i.
	between := func(i int) bool { return spans[i].start >= headEnd && spans[i].end <= tailStart }
	taken := make([]bool, len(lines))
	var order []int // the lines taken, the first to give up last
	used := 0
	take := func(i int) bool {
		// A line starts a run, with its marker, lengthens one, or joins two, which saves a marker.
		cost := spans[i].end - spans[i].start + mostShort
		if i > 0 && taken[i-1] {
			cost -= mostShort
		}
		if i+1 < len(taken) && taken[i+1] {
			cost -= mostShort
		}
		if used+cost > share {
			return false
		}
		taken[i], used, order = true, used+cost, append(order, i)
		return true
	}
	var opened []message
	for _, m := range messages {
		k := key(m.first)
		if seen[k] || !within(m.first, headEnd, tailStart) && !(between(m.first) && take(m.first)) {
			continue // a later, shorter line may still fit
		}
		seen[k], opened = true, append(opened, m)
	}
	for _, m := range opened {
		for i := m.first + 1; i < m.end; i++ {
			if between(i) && !take(i) {
				break
			}
		}
	}
	if len(order) == 0 {
		return "", false
	}
	// The head and tail take what the kept lines left, and what they now show is not repeated between them.
	headEnd, tailStart = lineCut(text, (limit-used-most)*3/4, (limit-used-most)/4, indivisible)
	seen = visible(headEnd, tailStart)
	order = slices.DeleteFunc(order, func(i int) bool { return !between(i) || seen[key(i)] })

	render := func(kept []int) string {
		parts := []lineSpan{{0, headEnd}}
		for _, i := range kept {
			parts = append(parts, spans[i])
		}
		parts = append(parts, lineSpan{tailStart, len(text)})
		all, allLines := len(text), len(lines)
		for _, p := range parts {
			all, allLines = all-(p.end-p.start), allLines-lineCount(text[p.start:p.end])
		}
		allLines = max(0, allLines) // a line shown in part at both its ends counts as two
		var b strings.Builder
		at, marked := 0, false
		gap := func(to int) {
			if to <= at {
				return
			}
			if at > 0 && text[at-1] != '\n' {
				b.WriteByte('\n')
			}
			n, l := to-at, lineCount(text[at:to])
			if marked {
				b.WriteString(short(n, l))
			} else {
				b.WriteString(first(n, l, all, allLines))
				marked = true
			}
		}
		for _, p := range parts {
			gap(p.start)
			b.WriteString(text[p.start:p.end])
			at = p.end
		}
		gap(len(text))
		return b.String()
	}
	// shared is what the kept lines take of their share, a marker counted for each run of them.
	shared := func(kept []int) (n int) {
		for j, i := range kept {
			n += spans[i].end - spans[i].start
			if j == 0 || kept[j-1] != i-1 {
				n += mostShort
			}
		}
		return n
	}
	// A line the plain cut shows whole, or one of a message it does, adds nothing to it.
	plainHead, plainTail := len(head0), len(text)-len(tail0)
	plain := visible(plainHead, plainTail)
	adds := func(i int) bool { return !within(i, plainHead, plainTail) && !plain[key(i)] }
	// Both bounds are held here, on the lines as they go out: dropping a line from between two others adds a marker.
	for ; slices.ContainsFunc(order, adds); order = order[:len(order)-1] {
		kept := slices.Sorted(slices.Values(order))
		if out := render(kept); len(out) <= limit && shared(kept) <= share {
			return out, true
		}
	}
	return "", false
}

// lineCut is where a head of at most head bytes ends and a tail of at most tail bytes starts. Both are at line ends,
// except where that would leave a part under half its size because one long line lies across it: the part then ends or
// starts inside that line, short of a character, as wholeCut's do. A line indivisible says so of (at is a byte of it)
// is left out instead.
func lineCut(text string, head, tail int, indivisible func(at int) bool) (headEnd, tailStart int) {
	most, last := wholeCut(text, head, tail)
	headEnd, tailStart = strings.LastIndexByte(most, '\n')+1, len(text)-len(last)
	if headEnd < head/2 && !indivisible(len(most)) {
		headEnd = len(most)
	}
	whole := len(text) - tail // where a tail of whole lines starts
	if whole > 0 && text[whole-1] != '\n' {
		if i := strings.IndexByte(text[whole:], '\n'); i >= 0 {
			whole += i + 1
		} else {
			whole = len(text)
		}
	}
	if len(text)-whole >= tail/2 || indivisible(tailStart) {
		tailStart = whole
	}
	return headEnd, tailStart
}
