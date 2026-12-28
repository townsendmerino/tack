package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/wailsapp/wails/v3/pkg/fluidui"
)

func TestSplitStreamingMarkdownBlocks_SealsCompletedBlocksAndRespectsFencesListsQuotes(t *testing.T) {
	t.Parallel()

	// 1. Single unfinished paragraph stays in tail.
	sealed, tail := SplitStreamingMarkdownBlocks("# Plan\n\nFirst paragraph still typing")
	if len(sealed) != 1 || sealed[0] != "# Plan" || tail != "First paragraph still typing" {
		t.Fatalf("after heading + open para: sealed=%q tail=%q", sealed, tail)
	}

	// 2. Blank lines INSIDE an open code fence must never seal prematurely.
	inFence := "# Plan\n\n```go\nfunc a() {}\n\nfunc b() {}\n"
	sealed, tail = SplitStreamingMarkdownBlocks(inFence)
	if len(sealed) != 1 || sealed[0] != "# Plan" || !strings.HasPrefix(tail, "```go\n") {
		t.Fatalf("open fence with blank line split prematurely: sealed=%q tail=%q", sealed, tail)
	}

	// Closing the fence and completing the first line of the next paragraph seals the fence block.
	afterFence := inFence + "```\n\nNext paragraph line 1.\nMore"
	sealed, tail = SplitStreamingMarkdownBlocks(afterFence)
	if len(sealed) != 2 || !strings.HasPrefix(sealed[1], "```go\n") || !strings.HasSuffix(sealed[1], "```") {
		t.Fatalf("closed fence not sealed: sealed=%q tail=%q", sealed, tail)
	}
	if tail != "Next paragraph line 1.\nMore" {
		t.Fatalf("unexpected tail after closed fence: %q", tail)
	}

	// 3. Outer 4-tilde fence containing inner 3-backtick fence stays one block.
	nestedFence := "~~~~md\nExample:\n\n```go\nx := 1\n```\n\nStill inside tilde fence\n~~~~\n\nAfter.\n"
	sealed, tail = SplitStreamingMarkdownBlocks(nestedFence)
	if len(sealed) != 1 || !strings.HasPrefix(sealed[0], "~~~~md\n") || !strings.HasSuffix(sealed[0], "~~~~") || strings.TrimSpace(tail) != "After." {
		t.Fatalf("nested fence split wrong: sealed=%q tail=%q", sealed, tail)
	}

	// 4. Multi-paragraph blockquote across a blank line stays together until a non-quote block starts.
	quoteDoc := "> Quote part 1\n\n> Quote part 2\n\nOutside paragraph.\n"
	sealed, tail = SplitStreamingMarkdownBlocks(quoteDoc)
	if len(sealed) != 1 || !strings.Contains(sealed[0], "Quote part 1") || !strings.Contains(sealed[0], "Quote part 2") {
		t.Fatalf("multi-paragraph blockquote split prematurely: sealed=%q tail=%q", sealed, tail)
	}
	if strings.TrimSpace(tail) != "Outside paragraph." {
		t.Fatalf("quote tail = %q", tail)
	}

	// 5. Loose list / indented list item continuation stays one list block until a non-list block starts.
	listDoc := "- item one\n\n  indented continuation\n\n- item two\n\n## Next section\n"
	sealed, tail = SplitStreamingMarkdownBlocks(listDoc)
	if len(sealed) != 1 || !strings.Contains(sealed[0], "- item one") || !strings.Contains(sealed[0], "- item two") {
		t.Fatalf("loose list split prematurely: sealed=%q tail=%q", sealed, tail)
	}
	if strings.TrimSpace(tail) != "## Next section" {
		t.Fatalf("list tail = %q", tail)
	}
}

func TestStabilizeStreamingMarkdown_HoldsPartialTablesLinksAndFenceBoundaries(t *testing.T) {
	t.Parallel()

	// 1. GFM Table stages: zero raw-pipe flash during header/delimiter, and zero mid-row column jitter.
	if got := StabilizeStreamingMarkdown("| Renderer | Chat 5k"); got != "" {
		t.Fatalf("unfinished table header should hold, got %q", got)
	}
	if got := StabilizeStreamingMarkdown("| Renderer | Chat 5k |\n"); got != "" {
		t.Fatalf("single header line awaiting delimiter check should hold, got %q", got)
	}
	if got := StabilizeStreamingMarkdown("| Renderer | Chat 5k |\n| --- | -"); got != "" {
		t.Fatalf("unfinished delimiter row should hold header+delim, got %q", got)
	}
	confirmedTable := "| Renderer | Chat 5k |\n| --- | ---: |\n"
	if got := StabilizeStreamingMarkdown(confirmedTable); got != confirmedTable {
		t.Fatalf("confirmed table should render immediately, got %q", got)
	}
	withRow1AndPartialRow2 := confirmedTable + "| flowdown | 9 ms |\n| react-markdown | 21"
	wantRow1Only := confirmedTable + "| flowdown | 9 ms |\n"
	if got := StabilizeStreamingMarkdown(withRow1AndPartialRow2); got != wantRow1Only {
		t.Fatalf("partial table body row should hold:\ngot:  %q\nwant: %q", got, wantRow1Only)
	}
	// Rejected candidate header ("| not a table\nPlain text") immediately releases as soon as non-delimiter char arrives.
	nonTable := "| literal pipe line\nPlain second line"
	if got := StabilizeStreamingMarkdown(nonTable); got != nonTable {
		t.Fatalf("rejected table candidate should render immediately, got %q", got)
	}

	// 2. Inline link & image anti-flicker: show label, hide half-typed URL, leave brackets/code untouched.
	if got := StabilizeStreamingMarkdown("Read the [design guide](https://example.com/long/unclosed"); got != "Read the design guide" {
		t.Fatalf("half link = %q, want %q", got, "Read the design guide")
	}
	if got := StabilizeStreamingMarkdown("See [ADR-015](https://wails.io) and [**plan**](file:///Users/test/plan"); got != "See [ADR-015](https://wails.io) and **plan**" {
		t.Fatalf("second half link = %q", got)
	}
	if got := StabilizeStreamingMarkdown("Preview: ![Desktop screenshot](https://cdn.example/shot"); got != "Preview: Desktop screenshot" {
		t.Fatalf("half image = %q", got)
	}
	if got := StabilizeStreamingMarkdown("Check [servers.nobara] in config"); got != "Check [servers.nobara] in config" {
		t.Fatalf("plain bracket section mutated: %q", got)
	}
	if got := StabilizeStreamingMarkdown("Inline code `[keep](https://half`"); got != "Inline code `[keep](https://half`" {
		t.Fatalf("inline code mutated: %q", got)
	}

	// 3. Open code fence preserves pipes/links verbatim, holds half-typed fence opener info string and closing fence ticks.
	if got := StabilizeStreamingMarkdown("Intro\n\n```g"); strings.Contains(got, "```") {
		t.Fatalf("incomplete fence opener should hold until newline, got %q", got)
	}
	inCode := "```go\nx := a | b\nm := call[T](arg\n"
	if got := StabilizeStreamingMarkdown(inCode); got != inCode {
		t.Fatalf("open code fence content mutated:\ngot:  %q\nwant: %q", got, inCode)
	}
	closingTicks := inCode + "``"
	if got := StabilizeStreamingMarkdown(closingTicks); got != inCode {
		t.Fatalf("partial closing fence ticks inside code block should hold:\ngot:  %q\nwant: %q", got, inCode)
	}

	// 4. Incomplete trailing multi-byte UTF-8 rune never emits invalid UTF-8 / replacement char.
	fullUTF8 := "latency → 2.7 ms 🧪"
	for cut := 1; cut <= 3; cut++ {
		got := StabilizeStreamingMarkdown(fullUTF8[:len(fullUTF8)-cut])
		if !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
			t.Fatalf("cut -%d produced invalid UTF-8: %q", cut, got)
		}
	}
}

func TestStreamingMarkdown_CutAtEveryByteOffsetInvariants(t *testing.T) {
	t.Parallel()

	doc := strings.Join([]string{
		"# Streaming Architecture — Plan 🧪",
		"We route deltas through `SplitStreamingMarkdownBlocks` → `StabilizeStreamingMarkdown` so [apps/desktop](file:///repo/apps/desktop/app.go) stays O(active_block) and ![diagram](https://example.com/arch.png) renders cleanly.",
		"| Stage | Complexity | Selection | Notes |",
		"| --- | :---: | ---: | --- |",
		"| Full `SetText` | O(N²) | Reset on `33ms` | Escaped \\| pipe and `a|b` code |",
		"| Sealed blocks | O(block) | Preserved ✓ | Zero layout thrash — λ |",
		"```go\nfunc stream(chunks []string) error {\n\tfor _, c := range chunks {\n\t\tif len(c) == 0 {\n\t\t\tcontinue\n\t\t}\n\t\tapply(c)\n\t}\n\treturn nil\n}\n```",
		"> Multi-paragraph note:\n>\n> Second quote paragraph with [link](https://v3.wails.io/blog).",
		"- [x] Seal finished blocks\n\n  Indented detail under first task\n\n- [ ] Buffer half-streamed table rows & `(url` tails",
		"~~~~markdown\nNested fence example:\n\n```bash\ngo test -tags purego ./...\n```\n~~~~",
		"Final summary paragraph with `[servers.nobara]` and unicode arrows → ← ↔.",
	}, "\n\n")

	ui := fluidui.NewUI()
	view, err := ui.AddMarkdownView(fluidui.MarkdownViewOptions{
		ID:         "fuzz-md",
		AutoHeight: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	var prevSealed []string
	for i := 0; i <= len(doc); i++ {
		sealed, tail := SplitStreamingMarkdownBlocks(doc[:i])
		stab := StabilizeStreamingMarkdown(tail)

		for idx, blk := range sealed {
			if !utf8.ValidString(blk) {
				t.Fatalf("byte %d: sealed[%d] invalid UTF-8", i, idx)
			}
		}
		if !utf8.ValidString(stab) {
			t.Fatalf("byte %d: stabilized tail invalid UTF-8: %q", i, stab)
		}

		// Monotonic immutability invariant: once a block seals at offset i, no later offset j > i may drop or mutate it.
		if len(sealed) < len(prevSealed) {
			t.Fatalf("byte %d: sealed count shrank from %d to %d", i, len(prevSealed), len(sealed))
		}
		for k := range prevSealed {
			if sealed[k] != prevSealed[k] {
				t.Fatalf("byte %d: sealed[%d] mutated!\nprev: %q\nnow:  %q", i, k, prevSealed[k], sealed[k])
			}
		}
		prevSealed = slices.Clone(sealed)

		// Exercise FluidUI's real parser + layout on every structural boundary and every 19th byte cut.
		if i == len(doc) || i%19 == 0 || (i > 0 && (doc[i-1] == '\n' || doc[i-1] == '|' || doc[i-1] == ')' || doc[i-1] == '`')) {
			if err := view.SetText(stab); err != nil {
				t.Fatalf("byte %d: SetText failed: %v", i, err)
			}
			if err := ui.Layout(fluidui.Rect{W: 760, H: 820}); err != nil {
				t.Fatalf("byte %d: Layout failed: %v", i, err)
			}
		}
	}

	if len(prevSealed) < 6 {
		t.Fatalf("expected >= 6 sealed blocks by end of document, got %d (%q)", len(prevSealed), prevSealed)
	}
}

func TestDesktopStreamingMarkdown_PreservesSelectionAcrossDeltasAndTurnEnd(t *testing.T) {
	t.Parallel()

	app, err := NewDesktopApp(AppConfig{
		Workspace:   t.TempDir(),
		InitialMode: proto.ModePlan,
		NoConnect:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ui := fluidui.NewUI()
	app.ui = ui
	if err := ui.AddTree(app.buildRoot()); err != nil {
		t.Fatal(err)
	}
	if err := ui.Layout(fluidui.Rect{W: 1280, H: 820}); err != nil {
		t.Fatal(err)
	}

	// Start a user turn.
	sendEv := func(seq int64, typ proto.EventType, payload any) {
		ev := mustEvent(t, seq, typ, payload)
		app.fold.Apply(ev, true)
		if typ == proto.EvAssistantDelta {
			app.syncStreamingDeltaOnUI(app.fold.StreamThinking.String(), app.fold.StreamText.String())
		} else {
			app.syncActiveViewOnUI(typ)
		}
	}

	sendEv(1, proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("Draft plan")}})
	sendEv(2, proto.EvRequestSent, proto.RequestSent{Request: 1, Server: "goinfer@nobara", Model: "qwen3.6-35b", Prompt: 1200})

	// Stream thinking + first two blocks so block 0 ("First selectable architecture paragraph...") seals!
	var full strings.Builder
	streamChunk := func(s string) {
		full.WriteString(s)
		sendEv(0, proto.EvAssistantDelta, proto.AssistantDelta{Kind: "text", Text: s})
	}
	sendEv(0, proto.EvAssistantDelta, proto.AssistantDelta{Kind: "thinking", Text: "Analyzing layout & selection lifecycle..."})
	streamChunk("First selectable architecture paragraph for copy check.\n\n")
	streamChunk("## Second Section\n")

	if app.liveStream == nil || len(app.liveStream.sealed) < 1 {
		t.Fatalf("expected first paragraph to be sealed in app.liveStream; liveStream=%+v", app.liveStream)
	}
	firstBlockView := app.liveStream.sealed[0]
	firstBlockView.SetSelection(0, 29)
	wantSelected := firstBlockView.SelectedText()
	if wantSelected != "First selectable architecture" {
		t.Fatalf("initial SelectedText() = %q, want %q", wantSelected, "First selectable architecture")
	}

	// Now stream 15 more blocks of tables, code fences, and prose in small chunks while user holds selection on block 0.
	extra := "\nDetailed explanation with [FluidUI docs](https://v3.wails.io).\n\n" +
		"| Metric | Before | After |\n| --- | ---: | ---: |\n| Re-parse | O(N²) | O(block) |\n| Selection | Lost | Kept |\n\n" +
		"```go\nfunc applyDelta(s string) {\n\tprintln(s)\n}\n```\n\n" +
		"Concluding notes on zero-flicker streaming."
	for i := 0; i < len(extra); i += 17 {
		end := min(i+17, len(extra))
		streamChunk(extra[i:end])
		if got := firstBlockView.SelectedText(); got != wantSelected {
			t.Fatalf("selection wiped during delta at offset %d: got %q, want %q", i, got, wantSelected)
		}
	}

	// Finalize the turn with AssistantMessage, Usage, and TurnEnd — selection on block 0 must STILL survive!
	reused := 1000
	sendEv(3, proto.EvAssistantMessage, proto.AssistantMessage{
		Request: 1,
		Content: []proto.ModelBlock{
			{Type: "thinking", Thinking: "Analyzing layout & selection lifecycle..."},
			{Type: "text", Text: full.String()},
		},
		StopReason: "end_turn",
	})
	sendEv(4, proto.EvUsage, proto.Usage{Request: 1, Server: "goinfer@nobara", Prompt: 1400, Reused: &reused, Output: 180, WallMS: 2100})
	sendEv(5, proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopEndTurn})

	if got := firstBlockView.SelectedText(); got != wantSelected {
		t.Fatalf("selection wiped on AssistantMessage/Usage/TurnEnd: got %q, want %q", got, wantSelected)
	}
}

func TestDesktopStreamingMarkdown_35KBPlanReplyCumulativeLatency(t *testing.T) {
	// Build a realistic ~35 KB plan-mode reply (~70 blocks: prose with links, GFM tables, Go code fences).
	var b strings.Builder
	b.WriteString("# Cross-Platform Streaming & Layout Plan\n\n")
	for sec := 1; sec <= 32; sec++ {
		fmt.Fprintf(&b, "## Wave %d — Incremental Layout & Protocol Verification\n\n", sec)
		fmt.Fprintf(&b, "In wave %d we update [stream_markdown.go](file:///repo/apps/desktop/stream_markdown.go) and verify against [DESIGN.md](https://github.com/townsendmerino/tack/blob/main/docs/design/DESIGN.md) that completed blocks stay frozen while active blocks coalesce at `33 ms`.\n\n", sec)
		b.WriteString("| Component | Input Size | Strategy | Frame Budget | Status |\n")
		b.WriteString("| --- | ---: | --- | ---: | :---: |\n")
		for r := 1; r <= 5; r++ {
			fmt.Fprintf(&b, "| `module_%d_%d` | %d KB | Sealed prefix + stabilized tail | < 16.0 ms | PASS |\n", sec, r, sec*r*4)
		}
		b.WriteString("\n```go\n")
		fmt.Fprintf(&b, "func runWave%d(ctx context.Context, items []TranscriptItem) error {\n", sec)
		b.WriteString("\tfor i, it := range items {\n\t\tif it.Streaming && it.Kind == BlockAssistant {\n\t\t\tsealed, tail := SplitStreamingMarkdownBlocks(it.Text)\n\t\t\t_ = sealed\n\t\t\t_ = StabilizeStreamingMarkdown(tail)\n\t\t}\n\t\t_ = i\n\t}\n\treturn ctx.Err()\n}\n```\n\n")
	}
	reply := b.String()
	if len(reply) < 30_000 {
		t.Fatalf("expected >= 30 KB fixture, got %d bytes", len(reply))
	}

	const chunkBytes = 80 // ~20 tokens / 33ms coalesced UI tick (~450 UI updates across 35 KB)
	viewport := fluidui.Rect{W: 1280, H: 820}

	runBaseline := func() (time.Duration, []time.Duration) {
		baseUI := fluidui.NewUI()
		var baseScroller *fluidui.MessageScroller
		var baseMD *fluidui.MarkdownView
		pad := fluidui.Edges{Top: 4, Right: 8, Bottom: 4, Left: 8}
		if err := baseUI.AddTree(fluidui.NewMessageScroller(fluidui.MessageScrollerOptions{
			Follow:   true,
			Gap:      10,
			Padding:  fluidui.AllEdges(12),
			MaxWidth: 760,
			Flex:     &fluidui.FlexStyle{Grow: 1, Width: fluidui.Px(760), Height: fluidui.Px(760)},
		}).Into(&baseScroller)); err != nil {
			t.Fatal(err)
		}
		_ = baseUI.Layout(viewport)

		steps := make([]time.Duration, 0, len(reply)/chunkBytes+2)
		tStart := time.Now()
		for end := chunkBytes; end <= len(reply)+chunkBytes; end += chunkBytes {
			prefix := reply[:min(end, len(reply))]
			t0 := time.Now()
			if baseMD == nil {
				_ = baseScroller.Append(fluidui.NewMarkdownView(fluidui.MarkdownViewOptions{
					Text: prefix, AutoHeight: true, Padding: &pad,
				}).ID("base-md").Into(&baseMD))
			} else {
				_ = baseMD.SetText(prefix)
			}
			_ = baseUI.Layout(viewport)
			steps = append(steps, time.Since(t0))
			if end >= len(reply) {
				break
			}
		}
		return time.Since(tStart), steps
	}

	runIncremental := func() (time.Duration, []time.Duration) {
		app, err := NewDesktopApp(AppConfig{Workspace: t.TempDir(), InitialMode: proto.ModePlan, NoConnect: true})
		if err != nil {
			t.Fatal(err)
		}
		incUI := fluidui.NewUI()
		app.ui = incUI
		if err := incUI.AddTree(app.buildRoot()); err != nil {
			t.Fatal(err)
		}
		_ = incUI.Layout(viewport)

		steps := make([]time.Duration, 0, len(reply)/chunkBytes+2)
		tStart := time.Now()
		for end := chunkBytes; end <= len(reply)+chunkBytes; end += chunkBytes {
			prefix := reply[:min(end, len(reply))]
			t0 := time.Now()
			app.syncStreamingDeltaOnUI("", prefix)
			steps = append(steps, time.Since(t0))
			if end >= len(reply) {
				break
			}
		}
		return time.Since(tStart), steps
	}

	// Interleaved A B B A comparison (CLAUDE.md) to cancel warm-up and scheduler drift.
	baseA1, baseSteps1 := runBaseline()
	incB1, incSteps1 := runIncremental()
	incB2, incSteps2 := runIncremental()
	baseA2, baseSteps2 := runBaseline()

	baseTotal := (baseA1 + baseA2) / 2
	incTotal := (incB1 + incB2) / 2

	allBaseSteps := append(baseSteps1, baseSteps2...)
	allIncSteps := append(incSteps1, incSteps2...)
	slices.Sort(allBaseSteps)
	slices.Sort(allIncSteps)

	baseP95 := allBaseSteps[len(allBaseSteps)*95/100]
	p50 := allIncSteps[len(allIncSteps)/2]
	p95 := allIncSteps[len(allIncSteps)*95/100]
	maxStep := allIncSteps[len(allIncSteps)-1]
	speedup := float64(baseTotal) / float64(max(incTotal, time.Microsecond))

	t.Logf("35 KB plan stream (%d bytes, %d updates/run, ABBA mean): baseline=%s (p95=%s) vs incremental=%s (%.2fx faster; step p50=%s p95=%s max=%s)",
		len(reply), len(incSteps1), baseTotal.Round(time.Millisecond), baseP95.Round(time.Microsecond),
		incTotal.Round(time.Millisecond), speedup, p50.Round(time.Microsecond), p95.Round(time.Microsecond), maxStep.Round(time.Microsecond))

	if incTotal >= baseTotal {
		t.Fatalf("expected incremental streaming (%s) to beat full SetText baseline (%s)", incTotal, baseTotal)
	}
	if p95 >= baseP95 {
		t.Fatalf("expected incremental p95 step (%s) < baseline p95 step (%s)", p95, baseP95)
	}
}

func TestDesktopStreamingMarkdown_RevisesOnlyChangedSealedBlock(t *testing.T) {
	t.Parallel()

	app, err := NewDesktopApp(AppConfig{Workspace: t.TempDir(), InitialMode: proto.ModePlan, NoConnect: true})
	if err != nil {
		t.Fatal(err)
	}
	ui := fluidui.NewUI()
	app.ui = ui
	if err := ui.AddTree(app.buildRoot()); err != nil {
		t.Fatal(err)
	}
	_ = ui.Layout(fluidui.Rect{W: 1280, H: 820})

	initial := "Block zero stays untouched and selectable.\n\nBlock one original text.\n\nBlock two untouched.\n\nOpen tail"
	app.syncStreamingDeltaOnUI("", initial)
	if app.liveStream == nil || len(app.liveStream.sealed) != 3 {
		t.Fatalf("expected 3 sealed blocks, got %+v", app.liveStream)
	}
	app.liveStream.sealed[0].SetSelection(0, 10)
	app.liveStream.sealed[2].SetSelection(0, 9)

	revised := "Block zero stays untouched and selectable.\n\nBlock one REVISED mid-stream.\n\nBlock two untouched.\n\nOpen tail grew"
	app.syncStreamingDeltaOnUI("", revised)

	if got := app.liveStream.sealed[1].Text(); got != "Block one REVISED mid-stream." {
		t.Fatalf("sealed[1] = %q, want revised text", got)
	}
	if got := app.liveStream.sealed[0].SelectedText(); got != "Block zero" {
		t.Fatalf("sealed[0] selection wiped when sealed[1] changed: %q", got)
	}
	if got := app.liveStream.sealed[2].SelectedText(); got != "Block two" {
		t.Fatalf("sealed[2] selection wiped when sealed[1] changed: %q", got)
	}
}

func BenchmarkStreamingMarkdown_100KBPlanReply(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("# 100 KB Streaming Plan Benchmark\n\n")
	for sec := 1; sb.Len() < 100_000; sec++ {
		fmt.Fprintf(&sb, "## Section %d — Architecture & Verification\n\n", sec)
		fmt.Fprintf(&sb, "Paragraph %d linking [stream_markdown.go](file:///repo/apps/desktop/stream_markdown.go) and [DESIGN.md](https://github.com/townsendmerino/tack/blob/main/docs/design/DESIGN.md).\n\n", sec)
		sb.WriteString("| Phase | Complexity | Selection | Budget |\n| --- | :---: | --- | ---: |\n")
		for r := 1; r <= 4; r++ {
			fmt.Fprintf(&sb, "| `step_%d_%d` | O(block) | Preserved | < 16 ms |\n", sec, r)
		}
		sb.WriteString("\n```go\nfunc step() error {\n\treturn nil\n}\n```\n\n")
	}
	reply := sb.String()
	const chunkBytes = 100
	viewport := fluidui.Rect{W: 1280, H: 820}

	b.Run("baseline_full_settext", func(b *testing.B) {
		for range b.N {
			ui := fluidui.NewUI()
			var scroller *fluidui.MessageScroller
			var md *fluidui.MarkdownView
			pad := fluidui.Edges{Top: 4, Right: 8, Bottom: 4, Left: 8}
			_ = ui.AddTree(fluidui.NewMessageScroller(fluidui.MessageScrollerOptions{
				Follow: true, Gap: 10, Padding: fluidui.AllEdges(12), MaxWidth: 760,
				Flex: &fluidui.FlexStyle{Grow: 1, Width: fluidui.Px(760), Height: fluidui.Px(760)},
			}).Into(&scroller))
			_ = ui.Layout(viewport)
			for end := chunkBytes; end <= len(reply)+chunkBytes; end += chunkBytes {
				prefix := reply[:min(end, len(reply))]
				if md == nil {
					_ = scroller.Append(fluidui.NewMarkdownView(fluidui.MarkdownViewOptions{
						Text: prefix, AutoHeight: true, Padding: &pad,
					}).Into(&md))
				} else {
					_ = md.SetText(prefix)
				}
				_ = ui.Layout(viewport)
				if end >= len(reply) {
					break
				}
			}
		}
	})

	b.Run("incremental_sealed_blocks", func(b *testing.B) {
		for range b.N {
			app, err := NewDesktopApp(AppConfig{Workspace: b.TempDir(), InitialMode: proto.ModePlan, NoConnect: true})
			if err != nil {
				b.Fatal(err)
			}
			ui := fluidui.NewUI()
			app.ui = ui
			_ = ui.AddTree(app.buildRoot())
			_ = ui.Layout(viewport)
			for end := chunkBytes; end <= len(reply)+chunkBytes; end += chunkBytes {
				prefix := reply[:min(end, len(reply))]
				app.syncStreamingDeltaOnUI("", prefix)
				if end >= len(reply) {
					break
				}
			}
		}
	})
}
