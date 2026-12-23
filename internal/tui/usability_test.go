package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/townsendmerino/tack/internal/proto"
)

// TestPickerCurrentMarkerNavigationAndStartupEsc checks active-session marking, no-op re-selection of the current
// session, PgUp/PgDn/Home/End navigation, and Esc leaving the startup picker when no session is open yet.
func TestPickerCurrentMarkerNavigationAndStartupEsc(t *testing.T) {
	fb := &fakeBackend{}
	var opened []proto.SessionID
	longTitle := strings.Repeat("refactor-auth-", 6)
	makePicker := func() *Picker {
		rows := []proto.SessionInfo{
			earlier("s_cur", longTitle, 5*time.Minute, proto.StatusIdle),
			earlier("s_2", "Second", time.Hour, proto.StatusIdle),
		}
		for i := 3; i <= 12; i++ {
			rows = append(rows, earlier(fmt.Sprintf("s_%d", i), fmt.Sprintf("Session %d", i), time.Duration(i)*time.Hour, proto.StatusIdle))
		}
		return &Picker{
			Workspace: "~/repo",
			Sessions:  rows,
			Current:   "s_cur",
			Open: func(id proto.SessionID) (Backend, error) {
				opened = append(opened, id)
				return fb, nil
			},
		}
	}

	// Startup picker (Backend == nil): Esc exits cleanly.
	startup := &App{Now: func() time.Time { return pickNow }, Picker: makePicker()}
	startup.Picker.Current = ""
	startup.Update(tea.WindowSizeMsg{Width: 80, Height: 10})
	_, quitCmd := startup.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !startup.quit || quitCmd == nil {
		t.Fatalf("Esc on startup picker: quit=%v cmd=%v, want true and tea.Quit", startup.quit, quitCmd != nil)
	}

	// Mid-session picker: Current row shows "(current)" even on a long title, and selecting it closes the picker
	// without calling Open or wiping the transcript.
	a := &App{Backend: fb, Now: func() time.Time { return pickNow }, Picker: makePicker()}
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 10})
	a.Screen.note("keep existing transcript")
	f := a.Frame()
	if !strings.Contains(f, "(current)") {
		t.Fatalf("current session row lacks (current) marker:\n%s", f)
	}
	pressKey(a, tea.KeyDown) // sel = 1 -> s_cur
	run(a, pressKey(a, tea.KeyEnter))
	if a.Picker != nil || len(opened) != 0 || len(a.Screen.entries) != 1 {
		t.Fatalf("selecting current session: picker=%v opened=%v entries=%d, want nil, none, 1", a.Picker, opened, len(a.Screen.entries))
	}

	// PgDn, PgUp, End, Home navigate the picker rows cleanly.
	p := makePicker()
	a.Picker = p
	_ = a.Frame()
	pressKey(a, tea.KeyPgDown)
	if p.sel <= 1 {
		t.Fatalf("after PgDn: sel=%d, want > 1", p.sel)
	}
	pressKey(a, tea.KeyEnd)
	if p.sel != len(p.Sessions) {
		t.Fatalf("after End: sel=%d, want %d", p.sel, len(p.Sessions))
	}
	pressKey(a, tea.KeyPgUp)
	if p.sel >= len(p.Sessions) {
		t.Fatalf("after PgUp: sel=%d, want < %d", p.sel, len(p.Sessions))
	}
	pressKey(a, tea.KeyHome)
	if p.sel != 0 {
		t.Fatalf("after Home: sel=%d, want 0", p.sel)
	}
}

// TestComposerCursorEditingAndViewport verifies cursor movement, mid-line insertion/deletion, word and line kills,
// soft-wrapping without left-clipping, and keeping the cursor line visible across >5 lines.
func TestComposerCursorEditingAndViewport(t *testing.T) {
	a := &App{Backend: &fakeBackend{}}
	a.Update(tea.WindowSizeMsg{Width: 30, Height: 12})

	typed(a, "hello world")
	// Move left 5 ("world"), insert "brave "
	for range 5 {
		press(a, tea.KeyMsg{Type: tea.KeyLeft})
	}
	if !strings.Contains(a.Frame(), "> hello ▏world") {
		t.Fatalf("cursor not rendered mid-line:\n%s", a.Frame())
	}
	typed(a, "brave ")
	if string(a.input) != "hello brave world" {
		t.Fatalf("after mid-line insert: %q", string(a.input))
	}

	// Backspace at cursor deletes space after "brave"; Ctrl+W deletes "brave".
	press(a, tea.KeyMsg{Type: tea.KeyBackspace})
	if string(a.input) != "hello braveworld" {
		t.Fatalf("after Backspace at cursor: %q", string(a.input))
	}
	press(a, tea.KeyMsg{Type: tea.KeyCtrlW})
	if string(a.input) != "hello world" {
		t.Fatalf("after Ctrl+W: %q, want %q", string(a.input), "hello world")
	}

	// Home / Ctrl+A, Delete, Ctrl+D on non-empty input, End / Ctrl+E.
	press(a, tea.KeyMsg{Type: tea.KeyCtrlA})
	press(a, tea.KeyMsg{Type: tea.KeyDelete})
	if string(a.input) != "ello world" {
		t.Fatalf("after Ctrl+A + Delete: %q", string(a.input))
	}
	press(a, tea.KeyMsg{Type: tea.KeyCtrlD})
	if a.quit || string(a.input) != "llo world" {
		t.Fatalf("after Ctrl+D on non-empty: quit=%v input=%q", a.quit, string(a.input))
	}
	press(a, tea.KeyMsg{Type: tea.KeyCtrlE})
	press(a, tea.KeyMsg{Type: tea.KeyBackspace, Alt: true})
	if string(a.input) != "llo " {
		t.Fatalf("after Ctrl+E + Alt+Backspace: %q", string(a.input))
	}

	// Ctrl+K kills to end of line; Ctrl+U kills to start of line.
	typed(a, "alpha beta")
	press(a, tea.KeyMsg{Type: tea.KeyHome})
	for range 4 {
		press(a, tea.KeyMsg{Type: tea.KeyRight})
	}
	press(a, tea.KeyMsg{Type: tea.KeyCtrlK})
	if string(a.input) != "llo " {
		t.Fatalf("after Ctrl+K: %q, want %q", string(a.input), "llo ")
	}
	press(a, tea.KeyMsg{Type: tea.KeyCtrlU})
	if string(a.input) != "" {
		t.Fatalf("after Ctrl+U: %q, want empty", string(a.input))
	}

	// Soft-wrapping long single-line input keeps the start visible when fits in 5 rows.
	typed(a, "START-"+strings.Repeat("x", 35)+"-END")
	f := a.Frame()
	if !strings.Contains(f, "> START-") || !strings.Contains(f, "-END▏") {
		t.Fatalf("long line should soft-wrap preserving start and cursor end:\n%s", f)
	}

	// Multi-line >5 lines keeps the cursor line visible when moved to line 0.
	a = &App{Backend: &fakeBackend{}}
	a.Update(tea.WindowSizeMsg{Width: 40, Height: 14})
	for i := 1; i <= 7; i++ {
		if i > 1 {
			press(a, tea.KeyMsg{Type: tea.KeyCtrlJ})
		}
		typed(a, fmt.Sprintf("line-%d", i))
	}
	for range len(a.input) {
		press(a, tea.KeyMsg{Type: tea.KeyLeft})
	}
	if f := a.Frame(); !strings.Contains(f, "> ▏line-1") {
		t.Fatalf("cursor at line 1 of 7 not kept visible:\n%s", f)
	}
}

// TestCtrlCSafetyAndCtrlDQuit verifies Maintainer Decision 4 for Ctrl+C and Ctrl+D.
func TestCtrlCSafetyAndCtrlDQuit(t *testing.T) {
	fb := &fakeBackend{}
	a := &App{Backend: fb}
	a.Update(tea.WindowSizeMsg{Width: 60, Height: 12})

	// 1. Non-empty composer: Ctrl+C clears draft instead of quitting.
	typed(a, "precious draft")
	press(a, tea.KeyMsg{Type: tea.KeyCtrlC})
	if a.quit || len(a.input) != 0 {
		t.Fatalf("Ctrl+C with draft: quit=%v input=%q, want false and empty", a.quit, string(a.input))
	}

	// 2. Empty composer while turn is running: first Ctrl+C cancels turn, second consecutive Ctrl+C quits.
	a.Update(EventMsg(event(t, proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "s", Model: "m"})))
	press(a, tea.KeyMsg{Type: tea.KeyCtrlC})
	if a.quit || fb.cancels != 1 {
		t.Fatalf("1st Ctrl+C during running turn: quit=%v cancels=%d, want false, 1", a.quit, fb.cancels)
	}
	press(a, tea.KeyMsg{Type: tea.KeyCtrlC})
	if !a.quit {
		t.Fatal("2nd consecutive Ctrl+C during running turn did not quit")
	}

	// 3. Empty composer when idle: single Ctrl+C quits immediately; Ctrl+D on empty always quits.
	idle := &App{Backend: &fakeBackend{}}
	press(idle, tea.KeyMsg{Type: tea.KeyCtrlC})
	if !idle.quit {
		t.Fatal("Ctrl+C when idle and empty did not quit")
	}
	busyCtrlD := &App{Backend: &fakeBackend{}}
	busyCtrlD.Update(EventMsg(event(t, proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "s", Model: "m"})))
	press(busyCtrlD, tea.KeyMsg{Type: tea.KeyCtrlD})
	if !busyCtrlD.quit {
		t.Fatal("Ctrl+D on empty composer did not quit")
	}
}

// TestApprovalKeystrokeHijackGuard checks that non-empty composer text prevents single-letter a/s/d/e hijacking and
// avoids swallowing keystrokes during questionWait, while Tab to transcript allows answering without losing the draft.
func TestApprovalKeystrokeHijackGuard(t *testing.T) {
	t0 := time.Unix(2000, 0)
	now := t0
	fb := &fakeBackend{}
	a := &App{Backend: fb, Now: func() time.Time { return now }}
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 18})

	typed(a, "please ")
	a.Update(EventMsg(ev(t, 1, proto.EvToolCall, proto.ToolCall{ID: "c1", Name: "bash", Input: []byte(`{"command":"rm x"}`)})))
	a.Update(EventMsg(ev(t, 2, proto.EvPermissionRequested, proto.PermissionRequested{
		ID: "c1", Tool: "bash", Mode: proto.ModeAsk, Command: "rm x", Rules: []string{"/bin/rm"},
	})))

	// Typing during the 1-second questionWait is not swallowed when len(a.input) > 0.
	typed(a, "add ")
	if string(a.input) != "please add " || len(fb.answers) != 0 {
		t.Fatalf("during questionWait with draft: input=%q answers=%v", string(a.input), fb.answers)
	}

	// Past questionWait, a/s/d/e still type into the composer instead of triggering an approval or rule edit.
	now = t0.Add(2 * time.Second)
	typed(a, "cases")
	if string(a.input) != "please add cases" || len(fb.answers) != 0 || a.rule != nil {
		t.Fatalf("after questionWait with draft: input=%q answers=%v rule=%v", string(a.input), fb.answers, a.rule)
	}
	if f := a.Frame(); !strings.Contains(f, "Tab to transcript") {
		t.Fatalf("missing draft-guard hint on approval prompt:\n%s", f)
	}

	// Tab to transcript keeps the draft and enables answering with 'a'.
	press(a, tea.KeyMsg{Type: tea.KeyTab})
	if !a.Screen.Focus {
		t.Fatal("Tab did not focus transcript")
	}
	if f := a.Frame(); !strings.Contains(f, "[a]llow") {
		t.Fatalf("transcript focus should show answer keys:\n%s", f)
	}
	press(a, rune1('a'))
	if len(fb.answers) != 1 || fb.answers[0].decision != proto.DecisionAllow || string(a.input) != "please add cases" {
		t.Fatalf("answering from transcript focus: answers=%+v input=%q", fb.answers, string(a.input))
	}
}

// TestTranscriptAutoScrollAndHalfPage checks auto-scrolling on Up/Down/j/k/g/G and Ctrl+U/Ctrl+D half-page scrolling.
func TestTranscriptAutoScrollAndHalfPage(t *testing.T) {
	a := &App{Backend: &fakeBackend{}}
	a.Update(tea.WindowSizeMsg{Width: 50, Height: 10})
	for i := 1; i <= 25; i++ {
		a.Screen.Apply(ev(t, int64(i), proto.EvUserMessage, proto.UserMessage{
			Content: []proto.ContentBlock{proto.Text(fmt.Sprintf("step-%02d", i))},
		}))
	}

	press(a, tea.KeyMsg{Type: tea.KeyTab})
	if f := a.Frame(); !strings.Contains(f, "▶ > step-25") {
		t.Fatalf("initial Tab focus missing step-25:\n%s", f)
	}

	// Step up past the viewport top: v.Scroll adjusts so selected entry is visible.
	for range 10 {
		press(a, rune1('k'))
	}
	if f := a.Frame(); !strings.Contains(f, "▶ > step-15") {
		t.Fatalf("after 10x k, step-15 not scrolled into view (scroll=%d):\n%s", a.Screen.Scroll, f)
	}

	// g jumps to step-01 and brings it into view.
	press(a, rune1('g'))
	if f := a.Frame(); !strings.Contains(f, "▶ > step-01") {
		t.Fatalf("after g, step-01 not scrolled into view (scroll=%d):\n%s", a.Screen.Scroll, f)
	}

	// j down several steps brings selected back into view when scrolling downward.
	for range 8 {
		press(a, rune1('j'))
	}
	if f := a.Frame(); !strings.Contains(f, "▶ > step-09") {
		t.Fatalf("after 8x j, step-09 not in view (scroll=%d):\n%s", a.Screen.Scroll, f)
	}

	// Ctrl+D and Ctrl+U scroll half-page in transcript focus without quitting.
	before := a.Screen.Scroll
	press(a, tea.KeyMsg{Type: tea.KeyCtrlD})
	if a.quit || a.Screen.Scroll >= before {
		t.Fatalf("after Ctrl+D in transcript: quit=%v scroll=%d (before %d)", a.quit, a.Screen.Scroll, before)
	}
	afterDown := a.Screen.Scroll
	press(a, tea.KeyMsg{Type: tea.KeyCtrlU})
	if a.Screen.Scroll <= afterDown {
		t.Fatalf("after Ctrl+U in transcript: scroll=%d (afterDown %d)", a.Screen.Scroll, afterDown)
	}
}

// TestStatusWindowWrapThinkingAndErgonomics covers Status.Window on Compaction, narrow <80-col status truncation,
// whitespace-preserving wrap, expandable thinking blocks, /new, /mode, ReleasedMsg errors, Esc closing panes, and
// the empty-transcript hint.
func TestStatusWindowWrapThinkingAndErgonomics(t *testing.T) {
	// 1. Empty transcript hint disappears once an entry arrives.
	var empty View
	if f := empty.Render(80, 8); !strings.Contains(f, "type a prompt · @ files · /help commands · Shift+Tab mode") {
		t.Fatalf("empty transcript missing hint:\n%s", f)
	}
	empty.Apply(ev(t, 1, proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("hello")}}))
	if f := empty.Render(80, 8); strings.Contains(f, "type a prompt · @ files") {
		t.Fatalf("non-empty transcript still shows empty hint:\n%s", f)
	}

	// 2. Status.Apply updates Window from Compaction, and narrow <80-col status truncates Model @ Server first.
	var st Status
	st.Apply(event(t, proto.EvSessionCreated, proto.SessionCreated{Model: "very-long-local-model-name-q4_k_m", Mode: proto.ModeAsk}))
	st.Apply(event(t, proto.EvCompaction, proto.Compaction{Request: 2, Prompt: 6000, Window: 16384}))
	st.Apply(event(t, proto.EvUsage, proto.Usage{Request: 2, Server: "goinfer@workstation", Prompt: 6000}))
	if st.Window != 16384 || !strings.Contains(st.Line(), "6.0k/16.4k") {
		t.Fatalf("status after compaction: window=%d line=%q", st.Window, st.Line())
	}
	var narrow View
	narrow.Status = st
	narrowFrame := narrow.Render(50, 4)
	lastLine := strings.Split(narrowFrame, "\n")[3]
	if !strings.Contains(lastLine, "ask") || !strings.Contains(lastLine, "6.0k/16.4k") {
		t.Fatalf("narrow 50-col status clipped mode/fill instead of model@server: %q", lastLine)
	}

	// 3. wrap preserves interior column spaces and leading unified-diff indentation.
	if got := wrap("col1    col2    col3", "", 40); len(got) != 1 || got[0] != "col1    col2    col3" {
		t.Fatalf("wrap collapsed interior spaces: %q", got)
	}
	if got := wrap("+    return x + 1", "  ", 40); len(got) != 1 || got[0] != "  +    return x + 1" {
		t.Fatalf("wrap collapsed diff indentation: %q", got)
	}

	// 4. Expandable thinking blocks via Enter/o, and x never adds "… (folded)" to thinking summary.
	a := &App{Backend: &fakeBackend{}}
	a.Update(tea.WindowSizeMsg{Width: 80, Height: 16})
	a.Update(EventMsg(ev(t, 1, proto.EvAssistantMessage, proto.AssistantMessage{
		Request: 1,
		Content: []proto.ModelBlock{{Type: "thinking", Thinking: "step one\nstep two"}},
	})))
	press(a, tea.KeyMsg{Type: tea.KeyTab})
	press(a, rune1('x'))
	if f := a.Frame(); strings.Contains(f, "… (folded)") {
		t.Fatalf("x turned thinking summary into … (folded):\n%s", f)
	}
	a.Screen.entries[0].expanded = false
	press(a, tea.KeyMsg{Type: tea.KeyEnter})
	if f := a.Frame(); !strings.Contains(f, "step one") || !strings.Contains(f, "step two") {
		t.Fatalf("Enter did not expand thinking block:\n%s", f)
	}
	press(a, rune1('o'))
	if f := a.Frame(); strings.Contains(f, "step one") {
		t.Fatalf("o did not collapse thinking block:\n%s", f)
	}
	press(a, tea.KeyMsg{Type: tea.KeyEsc})

	// 5. /mode ask, /mode auto (with confirmAuto), ReleasedMsg error, Esc closing pane when idle, and /new.
	fb := &fakeBackend{}
	fb2 := &fakeBackend{}
	var newCalls int
	mApp := &App{
		Backend: fb,
		Open: func(id proto.SessionID) (Backend, error) {
			newCalls++
			if id != "" {
				return nil, fmt.Errorf("unexpected id %q", id)
			}
			return fb2, nil
		},
	}
	mApp.Screen.Status.Window = 16384
	mApp.Update(tea.WindowSizeMsg{Width: 80, Height: 20})

	enter(mApp, "/mode ask")
	if !slices.Equal(fb.modes, []proto.Mode{proto.ModeAsk}) {
		t.Fatalf("/mode ask: modes=%v", fb.modes)
	}
	enter(mApp, "/mode auto")
	if !mApp.confirmAuto || len(fb.modes) != 1 {
		t.Fatalf("/mode auto did not wait for confirmAuto: confirm=%v modes=%v", mApp.confirmAuto, fb.modes)
	}
	press(mApp, rune1('y'))
	if len(fb.modes) != 2 || fb.modes[1] != proto.ModeAuto || !fb.confirmed[1] {
		t.Fatalf("confirming /mode auto: modes=%v confirmed=%v", fb.modes, fb.confirmed)
	}

	mApp.Update(ReleasedMsg{Err: errors.New("hold locked")})
	if !strings.Contains(mApp.Frame(), "hold locked") {
		t.Fatalf("ReleasedMsg error not shown:\n%s", mApp.Frame())
	}

	enter(mApp, "/todos")
	if mApp.pane != "todos" {
		t.Fatalf("pane=%q, want todos", mApp.pane)
	}
	press(mApp, tea.KeyMsg{Type: tea.KeyEsc})
	if mApp.pane != "" || fb.cancels != 0 {
		t.Fatalf("Esc while idle with open pane: pane=%q cancels=%d", mApp.pane, fb.cancels)
	}

	enter(mApp, "/new")
	if newCalls != 1 || mApp.Backend != fb2 || mApp.Screen.Status.Window != 16384 {
		t.Fatalf("after /new: calls=%d switched=%v window=%d", newCalls, mApp.Backend == fb2, mApp.Screen.Status.Window)
	}
}
