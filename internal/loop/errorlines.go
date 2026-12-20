package loop

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Keeping error lines in a cut result (Config.KeepErrorLines; docs/tasks/task-loop-lessons-from-codeaf-2026-12.md, L4).

// errorLineShare bounds what the kept lines take: with the markers between them, at most 1/errorLineShare of the cut's
// limit. The head and tail get the rest.
const errorLineShare = 4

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
	` panicked at `,              // cargo test
	`^test .* FAILED$`,           // cargo test
	`^npm (ERR!|error)( |$)`,     // npm
}, "|"))

var (
	goTestFail    = regexp.MustCompile(`^\s*--- FAIL:`)
	goTestMessage = regexp.MustCompile(`^\s+[^\s:]+\.go:\d+: `) // what t.Error and t.Log print under their test
	cargoLocation = regexp.MustCompile(`^\s+--> `)              // the line under a cargo error
)

// errorLines marks which of lines, each without its newline, read as errors: those errorLine matches, the line naming
// the place under a cargo error, and a go test message in an indented block that holds or touches a "--- FAIL:" line,
// so a failing test's assertion is kept and a passing test's log is not.
func errorLines(lines []string) []bool {
	marks := make([]bool, len(lines))
	for i, l := range lines {
		marks[i] = errorLine.MatchString(l) || i > 0 && cargoLocation.MatchString(l) && strings.HasPrefix(lines[i-1], "error")
	}
	indented := func(i int) bool { return strings.HasPrefix(lines[i], " ") || strings.HasPrefix(lines[i], "\t") }
	for a := 0; a < len(lines); a++ {
		if !indented(a) {
			continue
		}
		b := a
		for b < len(lines) && indented(b) {
			b++
		}
		if a > 0 && goTestFail.MatchString(lines[a-1]) || b < len(lines) && goTestFail.MatchString(lines[b]) ||
			slices.ContainsFunc(lines[a:b], goTestFail.MatchString) {
			for i := a; i < b; i++ {
				marks[i] = marks[i] || goTestMessage.MatchString(lines[i])
			}
		}
		a = b - 1
	}
	return marks
}

// lineSpan is a line's place in a text, its newline included.
type lineSpan struct{ start, end int }

// keepErrorLines cuts text, longer than limit, to at most limit bytes, every marker counted: a head and a tail that end
// at line ends and, between them, the omitted lines that read as errors, in their order, each whole and a repeated one
// once. Each gap says how much it left out, and the first also carries detail, told the bytes and lines left out in all.
// ok is false when the cut the caller makes otherwise (wholeCut of limit*3/4 and limit/4) omits no error line, or when
// the error lines that fit would show nothing that cut does not: the caller then makes that cut.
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
	marks := errorLines(lines)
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
	// The longest each marker can be, since no count in one exceeds the text's own.
	most, mostShort := len(first(len(text), len(lines), len(text), len(lines))), len(short(len(text), len(lines)))

	// visible is the lines a head ending at headEnd and a tail starting at tailStart show.
	visible := func(headEnd, tailStart int) map[string]bool {
		seen := map[string]bool{}
		for i, s := range spans {
			if s.end <= headEnd || s.start >= tailStart {
				seen[lines[i]] = true
			}
		}
		return seen
	}
	share := limit / errorLineShare
	small := limit - share - most
	if small <= 0 {
		return "", false
	}
	// Which lines fit is decided against the smallest head and tail they can leave, so a larger one only shows more.
	headEnd, tailStart := lineCut(text, small*3/4, small/4)
	seen := visible(headEnd, tailStart)
	var kept []int
	used := 0
	for i, s := range spans {
		if !marks[i] || s.start < headEnd || s.end > tailStart || seen[lines[i]] {
			continue
		}
		cost := s.end - s.start
		if len(kept) == 0 || kept[len(kept)-1] != i-1 {
			cost += mostShort
		}
		if used+cost > share {
			continue // a later, shorter line may still fit
		}
		kept, used, seen[lines[i]] = append(kept, i), used+cost, true
	}
	if len(kept) == 0 {
		return "", false
	}
	// The head and tail take what the kept lines left, and a line they now show is not repeated between them.
	headEnd, tailStart = lineCut(text, (limit-used-most)*3/4, (limit-used-most)/4)
	seen = visible(headEnd, tailStart)
	kept = slices.DeleteFunc(kept, func(i int) bool {
		return spans[i].start < headEnd || spans[i].end > tailStart || seen[lines[i]]
	})

	render := func() string {
		parts := []lineSpan{{0, headEnd}}
		for _, i := range kept {
			parts = append(parts, spans[i])
		}
		parts = append(parts, lineSpan{tailStart, len(text)})
		all, allLines := len(text), len(lines)
		for _, p := range parts {
			all, allLines = all-(p.end-p.start), allLines-lineCount(text[p.start:p.end])
		}
		var b strings.Builder
		at, marked := 0, false
		gap := func(to int) {
			if to <= at {
				return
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
	shared := func() (n int) {
		for j, i := range kept {
			n += spans[i].end - spans[i].start
			if j == 0 || kept[j-1] != i-1 {
				n += mostShort
			}
		}
		return n
	}
	// A line the plain cut shows whole adds nothing to it.
	plain := visible(len(head0), len(text)-len(tail0))
	adds := func(i int) bool { return !plain[lines[i]] }
	// Both bounds are held here, on the lines as they go out: dropping a line from between two others adds a marker.
	for ; slices.ContainsFunc(kept, adds); kept = kept[:len(kept)-1] {
		if out := render(); len(out) <= limit && shared() <= share {
			return out, true
		}
	}
	return "", false
}

// lineCut is where a head of at most head bytes ends and a tail of at most tail bytes starts, both at line ends. A line
// longer than its part leaves that part empty.
func lineCut(text string, head, tail int) (headEnd, tailStart int) {
	headEnd = strings.LastIndexByte(text[:head], '\n') + 1
	tailStart = len(text) - tail
	if tailStart > 0 && text[tailStart-1] != '\n' {
		if i := strings.IndexByte(text[tailStart:], '\n'); i >= 0 {
			return headEnd, tailStart + i + 1
		}
		return headEnd, len(text)
	}
	return headEnd, tailStart
}
