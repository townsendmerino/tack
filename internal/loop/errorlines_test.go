package loop

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/shell"
	"github.com/townsendmerino/tack/internal/tools"
)

// printShell is a shell whose every command prints out and exits 1.
type printShell struct{ out string }

func (p printShell) Run(context.Context, string, time.Duration) (shell.Result, error) {
	return shell.Result{Output: p.out, Exit: 1}, nil
}

// goTestOutput is a `go test -v` run of n passing tests with one failing test in the middle.
func goTestOutput(n int) string {
	var b strings.Builder
	for i := range n {
		if i == n/2 {
			b.WriteString("=== RUN   TestMiddle\n    middle_test.go:41: got 3, want 4\n--- FAIL: TestMiddle (0.01s)\n")
		}
		fmt.Fprintf(&b, "=== RUN   TestCase%04d\n    case_test.go:12: checking case %04d\n--- PASS: TestCase%04d (0.00s)\n", i, i, i)
	}
	b.WriteString("FAIL\nFAIL\texample.com/pkg\t0.412s\nFAIL\n")
	return b.String()
}

// printHarness is a session whose bash prints out, approved by the user, with keep_error_lines as given.
func printHarness(t *testing.T, out string, keep bool) *harness {
	t.Helper()
	h := newHarness(t, Budget{}, goinfertest.Calls("", "b1", "bash", `{"command":"go test -v ./..."}`), goinfertest.Says("ok"))
	cfg := h.sess.cfg
	cfg.Tools = tools.New(tools.Options{Write: true, Shell: printShell{out}, Blobs: h.st.Blobs})
	cfg.Perms = &perms.Engine{Root: h.ws.Root(), Path: os.Getenv("PATH")}
	cfg.Mode, cfg.Approve = proto.ModeAsk, &approver{answer: Approval{Allow: true}}
	cfg.KeepErrorLines = keep
	h.sess = New(cfg)
	return h
}

// TestKeepErrorLinesKeepsAFailureInTheMiddle: a failing test in the middle of a long run is cut with the setting off and
// kept with it on, on the path with fit_window and the one without.
func TestKeepErrorLinesKeepsAFailureInTheMiddle(t *testing.T) {
	out := goTestOutput(400)
	for _, fit := range []bool{false, true} {
		for _, keep := range []bool{false, true} {
			t.Run(fmt.Sprintf("fit=%v/keep=%v", fit, keep), func(t *testing.T) {
				h := printHarness(t, out, keep)
				h.sess.cfg.FitWindow = fit
				h.sess.Turn(context.Background(), "test it")
				fin := h.finished("b1")
				if !fin.Truncated || fin.Blob == "" {
					t.Fatalf("not cut: %d bytes", len(fin.Result))
				}
				for _, line := range []string{"    middle_test.go:41: got 3, want 4\n", "--- FAIL: TestMiddle (0.01s)\n"} {
					if got := strings.Contains(fin.Result, line); got != keep {
						t.Errorf("%q in the result: %v, want %v", line, got, keep)
					}
				}
				h.checkRebuild(t)
			})
		}
	}
}

// TestErrorLinePatterns: the fixed list, one line of each form, and lines that must not count.
func TestErrorLinePatterns(t *testing.T) {
	for _, l := range []string{
		"--- FAIL: TestX (0.00s)", "    --- FAIL: TestX/sub (0.00s)", "FAIL", "FAIL\texample.com/pkg\t0.2s",
		"panic: boom [recovered]", "internal/loop/fit.go:12:3: undefined: x", "vet: ./a.go:3:2: unreachable code",
		"FAILED tests/test_a.py::test_b - assert 1 == 2", "ERROR tests/test_a.py - ImportError", "E       assert 1 == 2",
		"error: could not compile `x`", "error[E0425]: cannot find value `y` in this scope",
		"thread 'tests::a' panicked at src/lib.rs:5:9:", "test tests::a ... FAILED", "npm ERR! Test failed.",
		"npm error code ELIFECYCLE",
	} {
		if !errorLines([]string{l})[0] {
			t.Errorf("%q does not count", l)
		}
	}
	for _, l := range []string{
		"--- PASS: TestX (0.00s)", "ok  \texample.com/pkg\t0.2s", "FAILURES", "=== RUN   TestPanic",
		"    a_test.go:12: a passing test's log", "a.go:12: no column", "Error handling is below", "warning: unused variable",
		"EOF", "npm warn deprecated x",
	} {
		if errorLines([]string{l})[0] {
			t.Errorf("%q counts", l)
		}
	}
	// The two forms that count by where they are.
	for _, c := range []struct {
		lines []string
		want  []bool
	}{
		{[]string{"--- FAIL: TestA (0.00s)", "    a_test.go:9: got 1", "ok"}, []bool{true, true, false}},
		{[]string{"=== RUN   TestA", "    a_test.go:9: got 1", "--- FAIL: TestA (0.00s)"}, []bool{false, true, true}},
		{[]string{"--- FAIL: TestA", "    --- FAIL: TestA/x", "        a_test.go:9: got 1"}, []bool{true, true, true}},
		{[]string{"=== RUN   TestA", "    a_test.go:9: a log", "--- PASS: TestA (0.00s)"}, []bool{false, false, false}},
		{[]string{"error[E0425]: no `y`", "  --> src/lib.rs:2:5"}, []bool{true, true}},
		{[]string{"warning: unused", "  --> src/lib.rs:2:5"}, []bool{false, false}},
	} {
		if got := errorLines(c.lines); !slices.Equal(got, c.want) {
			t.Errorf("%q: %v, want %v", c.lines, got, c.want)
		}
	}
}

var omittedMarker = regexp.MustCompile(`^\[… (\d+) bytes \(\d+ lines\) omitted`)

// checkKeptCut checks what every cut that keeps error lines promises, whatever it kept: within limit, valid UTF-8, each
// line a whole line of text in its order, and markers whose counts account for every byte left out.
func checkKeptCut(t *testing.T, text, cut string, limit int) {
	t.Helper()
	if len(cut) > limit {
		t.Fatalf("limit %d: %d bytes", limit, len(cut))
	}
	if !utf8.ValidString(cut) {
		t.Fatalf("limit %d: not valid UTF-8: %q", limit, cut)
	}
	at, omitted := 0, 0
	for line := range strings.Lines(cut) {
		if m := omittedMarker.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[1])
			omitted, at = omitted+n, at+n
			continue
		}
		if at+len(line) > len(text) || text[at:at+len(line)] != line || at > 0 && text[at-1] != '\n' {
			t.Fatalf("limit %d: %q is not the whole line at byte %d", limit, line, at)
		}
		at += len(line)
	}
	if at != len(text) {
		t.Fatalf("limit %d: the lines and markers account for %d of %d bytes (%d omitted)", limit, at, len(text), omitted)
	}
}

func testDetail(all, lines int) string {
	return fmt.Sprintf("; %d bytes, %d lines in all; read_output with handle \"h\" pages the rest", all, lines)
}

// TestKeptCutHoldsItsLimit: at every limit, over texts with few and many error lines, long lines, repeated lines, CRLF
// and characters of several bytes.
func TestKeptCutHoldsItsLimit(t *testing.T) {
	var many, wide strings.Builder
	for i := range 600 {
		fmt.Fprintf(&many, "ok line %d\nfile.go:%d:2: undefined: thing%d\n", i, i+1, i)
		fmt.Fprintf(&wide, "écrit ✓ 日本語 %d\r\n", i)
		if i%7 == 0 {
			fmt.Fprintf(&wide, "FAIL\tpaquet/é%d %s\r\n", i, strings.Repeat("ü", i%90))
		}
	}
	texts := []string{goTestOutput(300), many.String(), wide.String(),
		strings.Repeat("x", 9000) + "\nFAIL\n" + strings.Repeat("y", 9000),
		strings.Repeat("a\n", 4000) + "panic: once\n" + strings.Repeat("b\n", 4000) + "no newline at the end"}
	cuts := 0
	for _, text := range texts {
		for limit := 100; limit < len(text) && limit < 20000; limit += 131 {
			if cut, ok := keepErrorLines(text, limit, testDetail); ok {
				cuts++
				checkKeptCut(t, text, cut, limit)
			}
		}
	}
	if cuts < 150 {
		t.Fatalf("only %d cuts were made: the sweep checks nothing", cuts)
	}
}

// TestKeptCutTakesAShare: more error lines than the share holds keeps the first ones, in order, within the share, and
// the head and tail keep the rest of the limit.
func TestKeptCutTakesAShare(t *testing.T) {
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, "head %03d of the output, which is not an error\n", i)
	}
	for i := range 200 {
		fmt.Fprintf(&b, "file.go:%d:2: undefined: thing%03d\nbetween %03d\n", i+1, i, i)
	}
	for i := range 100 {
		fmt.Fprintf(&b, "tail %03d of the output, which is not an error\n", i)
	}
	const limit = 4096
	cut, ok := keepErrorLines(b.String(), limit, testDetail)
	if !ok {
		t.Fatal("nothing kept")
	}
	checkKeptCut(t, b.String(), cut, limit)
	n := strings.Count(cut, "undefined: thing")
	if n < 10 || n >= 200 {
		t.Fatalf("%d error lines kept", n)
	}
	for i := range n {
		if !strings.Contains(cut, fmt.Sprintf("thing%03d\n", i)) {
			t.Fatalf("the first %d errors are not the ones kept: thing%03d is missing", n, i)
		}
	}
	block := cut[strings.Index(cut, "thing000")-len("file.go:1:2: undefined: ") : strings.LastIndex(cut, fmt.Sprintf("thing%03d\n", n-1))+len("thing000\n")]
	if len(block) > limit/errorLineShare {
		t.Fatalf("the kept lines and their markers take %d bytes, over the share %d", len(block), limit/errorLineShare)
	}
	if !strings.Contains(cut, "head 000 of") || !strings.Contains(cut, "tail 099 of") {
		t.Fatalf("the head or the tail is gone:\n%s", cut)
	}
}

// TestKeptCutKeepsARepeatedLineOnce.
func TestKeptCutKeepsARepeatedLineOnce(t *testing.T) {
	filler := strings.Repeat("filler line\n", 500)
	text := filler + strings.Repeat("panic: the same thing\nmore filler\n", 50) + filler
	cut, ok := keepErrorLines(text, 2048, testDetail)
	if !ok || strings.Count(cut, "panic: the same thing\n") != 1 {
		t.Fatalf("ok %v, %d copies:\n%s", ok, strings.Count(cut, "panic: the same thing\n"), cut)
	}
}

// TestKeepErrorLinesChangesNothingWithoutOne: with no error line in the omitted middle, the result is byte for byte what
// it is with the setting off, on both paths: error lines the head and tail already show included.
func TestKeepErrorLinesChangesNothingWithoutOne(t *testing.T) {
	plain := strings.Repeat("nothing to see, ligne ✓\n", 2000)
	outputs := map[string]string{
		"no error line":   plain,
		"one at each end": "main.go:1:2: undefined: x\n" + plain + "FAIL\n",
		"one long line":   strings.Repeat("é", 20000),
		"a short result":  "--- FAIL: TestX\n",
	}
	for name, out := range outputs {
		for _, fit := range []bool{false, true} {
			var got []string
			for _, keep := range []bool{false, true} {
				h := printHarness(t, out, keep)
				h.sess.cfg.FitWindow = fit
				h.sess.Turn(context.Background(), "test it")
				got = append(got, h.finished("b1").Result)
			}
			if got[0] != got[1] {
				t.Errorf("%s, fit %v: the results differ:\noff: %q\non:  %q", name, fit, got[0], got[1])
			}
		}
	}
}

// TestKeepErrorLinesHoldsTheLimitThroughTheLoop: at tool.finished, where every result passes, a cut that keeps error
// lines is within the result cap and fit_window's room, names the handle, and stores the whole output.
func TestKeepErrorLinesHoldsTheLimitThroughTheLoop(t *testing.T) {
	out := goTestOutput(400)
	for _, c := range []struct {
		name           string
		maxBytes, room int // room is fit_window's, in tokens; 0 runs without it
	}{
		{"the default cap", 0, 0}, {"a small cap", 3000, 0}, {"the cap under fit_window", 2000, 4000}, {"the room", 0, 500},
	} {
		h := printHarness(t, out, true)
		limit := 16 << 10
		if c.maxBytes > 0 {
			h.sess.cfg.MaxResultBytes, limit = c.maxBytes, c.maxBytes
		}
		if c.room > 0 {
			h.sess.cfg.FitWindow, h.script.Window = true, fitUsed+c.room
			limit = min(limit, c.room*int(fitMaxRate))
		}
		h.sess.Turn(context.Background(), "test it")
		fin := h.finished("b1")
		if !strings.Contains(fin.Result, "got 3, want 4") || len(fin.Result) > limit {
			t.Errorf("%s: %d bytes, limit %d:\n%s", c.name, len(fin.Result), limit, fin.Result)
		}
		if !strings.Contains(fin.Result, fmt.Sprintf("read_output with handle %q", fin.Blob)) {
			t.Errorf("%s: the handle is not named:\n%s", c.name, fin.Result)
		}
		if full, err := h.st.Blobs.Get(fin.Blob); err != nil || string(full) != out+"[exit status 1]\n" {
			t.Errorf("%s: the whole output is not stored: %v", c.name, err)
		}
	}
}

// TestKeptCutAddsOrChangesNothing: when the lines that fit would show nothing the plain head-and-tail cut does not, there
// is no error-line cut. Here the only omitted error is too long for the share, and the plain cut already shows the short
// one.
func TestKeptCutAddsOrChangesNothing(t *testing.T) {
	text := padding(2940) + "x.go:3:4: boom\n" + padding(560) + "error: " + strings.Repeat("a", 2000) + "\n" + padding(3000)
	head, _ := wholeCut(text, 4096*3/4, 4096/4)
	if !strings.Contains(head, "boom") {
		t.Fatal("the plain cut does not show the short error: the case checks nothing")
	}
	if cut, ok := keepErrorLines(text, 4096, testDetail); ok {
		t.Errorf("a cut that adds no error line was made:\n%s", cut)
	}
}

// TestKeptCutSharesWithItsMarkers: the kept lines and the markers between them stay within their share after a line the
// head or tail came to show is dropped from between two others, which adds a marker.
func TestKeptCutSharesWithItsMarkers(t *testing.T) {
	const limit = 4096
	// Long first lines leave the head well under its part, so the limit does not trim what the share should.
	top := strings.Repeat(strings.Repeat("h", 700)+"\n", 5)
	for pad := 215; pad <= 230; pad++ {
		long := func(n int) string { return fmt.Sprintf("E   %d %s\n", n, strings.Repeat("a", pad)) }
		for back := 110; back <= 160; back++ {
			// The short lines come again at the end, where only the final, larger tail shows them.
			text := top + long(1) + "E\n" + long(2) + "E \n" + long(3) + "E  \n" + long(4) + padding(1500) + "E\nE \nE  \n" + padding(600) + strings.Repeat("z", back) + "\n"
			cut, ok := keepErrorLines(text, limit, testDetail)
			if !ok {
				continue
			}
			checkKeptCut(t, text, cut, limit)
			from := strings.Index(cut, "E   ")
			to := strings.LastIndex(cut, "E   ")
			to += strings.IndexByte(cut[to:], '\n') + 1
			if to-from > limit/errorLineShare {
				t.Fatalf("pad %d, back %d: the kept lines and their markers take %d of %d bytes", pad, back, to-from, limit/errorLineShare)
			}
		}
	}
}

// padding is about n bytes of lines that read as no error.
func padding(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "log %06d %s\n", i, strings.Repeat(".", max(0, min(20, n-b.Len()-12))))
	}
	return b.String()
}
