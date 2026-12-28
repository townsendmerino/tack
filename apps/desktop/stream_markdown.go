package main

import (
	"fmt"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/wailsapp/wails/v3/pkg/fluidui"
)

var liveStreamWidgetSeq atomic.Uint64

type streamBlockKind uint8

const (
	streamBlockNone streamBlockKind = iota
	streamBlockOther
	streamBlockQuote
	streamBlockIndentedCode
	streamBlockList
)

// SplitStreamingMarkdownBlocks partitions an in-flight Markdown reply into immutable sealed top-level blocks and the
// active trailing tail.
//
// Sealing decisions depend strictly on newline-terminated lines, so once a block enters sealed at byte offset i, no
// future appended bytes at offset j > i can ever drop or mutate sealed[0..k].
func SplitStreamingMarkdownBlocks(source string) (sealed []string, tail string) {
	norm := normalizeStreamingSource(source)
	if norm == "" {
		return nil, ""
	}

	rawLines := strings.Split(norm, "\n")
	hasPartial := !strings.HasSuffix(norm, "\n")
	completedCount := len(rawLines) - 1 // strings.Split("a\n", "\n") -> ["a", ""]
	if hasPartial {
		completedCount = len(rawLines) - 1
	}
	completed := rawLines[:completedCount]

	blockStart := 0
	firstBlank := -1
	hasContent := false
	kind := streamBlockNone

	inFence := false
	var fenceChar byte
	fenceLen := 0

	listOrdered := false
	listBaseIndent := 0

	classifyStart := func(idx int, line string) {
		blockStart = idx
		firstBlank = -1
		hasContent = true
		if ch, n, ok := parseStreamFenceOpener(line); ok {
			inFence, fenceChar, fenceLen = true, ch, n
			kind = streamBlockOther
			return
		}
		if streamLineIndent(line) >= 4 {
			kind = streamBlockIndentedCode
			return
		}
		if isStreamQuoteLine(line) {
			kind = streamBlockQuote
			return
		}
		if ord, ind, ok := parseStreamListMarker(line); ok {
			kind = streamBlockList
			listOrdered = ord
			listBaseIndent = ind
			return
		}
		kind = streamBlockOther
	}

	for idx, line := range completed {
		if inFence {
			if isStreamClosingFence(line, fenceChar, fenceLen) {
				inFence = false
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}

		if !hasContent {
			if isStreamBlankLine(line) {
				blockStart = idx + 1
				continue
			}
			classifyStart(idx, line)
			continue
		}

		if isStreamBlankLine(line) {
			if kind == streamBlockOther {
				// Paragraphs, headings, tables, thematic breaks, HTML blocks, and closed code fences never continue
				// across a blank line in CommonMark/GFM, so they seal immediately once the blank line's '\n' arrives.
				sealed = append(sealed, strings.Join(completed[blockStart:idx], "\n"))
				blockStart = idx + 1
				firstBlank = -1
				hasContent = false
				kind = streamBlockNone
				continue
			}
			if firstBlank < 0 {
				firstBlank = idx
			}
			continue
		}

		if firstBlank < 0 {
			// Contiguous non-blank line in the current block: notice if it opens a fence, quote, or list without a blank line.
			if ch, n, ok := parseStreamFenceOpener(line); ok {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if kind == streamBlockOther {
				if isStreamQuoteLine(line) {
					kind = streamBlockQuote
				} else if ord, ind, ok := parseStreamListMarker(line); ok {
					kind = streamBlockList
					listOrdered = ord
					listBaseIndent = ind
				}
			}
			continue
		}

		// A completed non-blank line arrived after one or more blank lines: check if it continues the open block.
		continues := false
		switch kind {
		case streamBlockQuote:
			continues = isStreamQuoteLine(line)
		case streamBlockIndentedCode:
			continues = streamLineIndent(line) >= 4
		case streamBlockList:
			if streamLineIndent(line) >= 2 {
				continues = true
			} else if ord, ind, ok := parseStreamListMarker(line); ok && ind <= listBaseIndent && ord == listOrdered {
				continues = true
			}
		}

		if continues {
			firstBlank = -1
			if ch, n, ok := parseStreamFenceOpener(line); ok {
				inFence, fenceChar, fenceLen = true, ch, n
			}
			continue
		}

		// Seal the finished block [blockStart : firstBlank) and start the next block at idx.
		sealedText := strings.Join(completed[blockStart:firstBlank], "\n")
		sealed = append(sealed, sealedText)
		classifyStart(idx, line)
	}

	// Build remaining tail from blockStart onward, trimming leading blank lines.
	for blockStart < completedCount && isStreamBlankLine(completed[blockStart]) {
		blockStart++
	}
	if blockStart >= completedCount {
		if hasPartial {
			return sealed, rawLines[len(rawLines)-1]
		}
		return sealed, ""
	}

	var tb strings.Builder
	for i := blockStart; i < completedCount; i++ {
		tb.WriteString(completed[i])
		tb.WriteByte('\n')
	}
	if hasPartial {
		tb.WriteString(rawLines[len(rawLines)-1])
	}
	return sealed, tb.String()
}

// StabilizeStreamingMarkdown filters the active trailing Markdown block during streaming so half-typed GFM table
// headers/delimiters/rows, unclosed [label](url destinations, partial fence openers/closers, and split multi-byte UTF-8
// codepoints do not flicker or thrash layout between frames.
func StabilizeStreamingMarkdown(tail string) string {
	norm := normalizeStreamingSource(tail)
	if norm == "" {
		return ""
	}

	rawLines := strings.Split(norm, "\n")
	hasPartial := !strings.HasSuffix(norm, "\n")
	completedCount := len(rawLines) - 1
	completed := rawLines[:completedCount]
	partial := ""
	if hasPartial {
		partial = rawLines[len(rawLines)-1]
	}

	inFence := false
	var fenceChar byte
	fenceLen := 0
	for _, line := range completed {
		if !inFence {
			if ch, n, ok := parseStreamFenceOpener(line); ok {
				inFence, fenceChar, fenceLen = true, ch, n
			}
		} else if isStreamClosingFence(line, fenceChar, fenceLen) {
			inFence, fenceChar, fenceLen = false, 0, 0
		}
	}

	if inFence {
		if hasPartial && isPartialClosingFenceLine(partial, fenceChar) {
			return joinLinesWithTrailingNewline(completed)
		}
		return norm
	}

	// Outside an open code fence:
	// 1. Hold an incomplete opening fence line (e.g. "```g") until '\n' locks in the language info string.
	if hasPartial {
		if _, _, ok := parseStreamFenceOpener(partial); ok {
			return strings.TrimRight(joinLinesWithTrailingNewline(completed), "\n")
		}
	}

	// 2. GFM pipe-table anti-flicker on the trailing contiguous non-blank segment.
	segStart := completedCount
	for segStart > 0 && !isStreamBlankLine(completed[segStart-1]) {
		segStart--
	}
	seg := completed[segStart:]

	switch {
	case len(seg) == 0 && hasPartial:
		if startsWithPipeCell(partial) {
			return strings.TrimRight(joinLinesWithTrailingNewline(completed[:segStart]), "\n")
		}

	case len(seg) == 1:
		if !hasPartial {
			// Single completed line starting with '|': hold until line 2 begins so a table header never flashes as raw pipes.
			if startsWithPipeCell(seg[0]) {
				return strings.TrimRight(joinLinesWithTrailingNewline(completed[:segStart]), "\n")
			}
		} else if hasUnescapedPipeOutsideCode(seg[0]) && isTableDelimiterPrefix(partial) {
			// Line 1 has pipe cells and line 2 is typing a delimiter row ("| --- | -"): hold both until line 2 finishes.
			return strings.TrimRight(joinLinesWithTrailingNewline(completed[:segStart]), "\n")
		}

	case len(seg) >= 2 && hasPartial:
		if isValidGFMTableSegment(seg) {
			// Confirmed GFM table: hold the unfinished trailing body row until its '\n' arrives so column widths don't jump.
			return joinLinesWithTrailingNewline(completed)
		}
	}

	// 3. Inline link & image URL anti-flicker on the trailing unfinished line.
	if hasPartial {
		cleanPartial := stripTrailingHalfLink(partial)
		if cleanPartial == partial {
			return norm
		}
		return joinLinesWithTrailingNewline(completed) + cleanPartial
	}

	return norm
}

func normalizeStreamingSource(s string) string {
	s = trimIncompleteUTF8Tail(s)
	// Strip a trailing '\r' that may be the first half of a split "\r\n" chunk boundary.
	s = strings.TrimSuffix(s, "\r")
	if strings.Contains(s, "\r") {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		s = strings.ReplaceAll(s, "\r", "\n")
	}
	return s
}

func trimIncompleteUTF8Tail(s string) string {
	n := len(s)
	if n == 0 {
		return ""
	}
	// Walk back over at most 3 UTF-8 continuation bytes (10xxxxxx).
	i := n - 1
	steps := 0
	for i >= 0 && steps < 3 && (s[i]&0xC0) == 0x80 {
		i--
		steps++
	}
	if i < 0 {
		// Orphan continuation bytes at the start of string.
		return ""
	}
	lead := s[i]
	if lead < 0x80 {
		if i == n-1 {
			return s
		}
		// ASCII followed by orphan continuation bytes.
		return s[:i+1]
	}
	want := 0
	switch {
	case lead >= 0xC2 && lead <= 0xDF:
		want = 2
	case lead >= 0xE0 && lead <= 0xEF:
		want = 3
	case lead >= 0xF0 && lead <= 0xF4:
		want = 4
	default:
		// Invalid lead byte at tail.
		return s[:i]
	}
	if n-i < want {
		return s[:i]
	}
	if r, width := utf8.DecodeRuneInString(s[i:]); r == utf8.RuneError && width == 1 {
		return s[:i]
	}
	return s
}

func joinLinesWithTrailingNewline(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

func isStreamBlankLine(line string) bool {
	for i := 0; i < len(line); i++ {
		if line[i] != ' ' && line[i] != '\t' {
			return false
		}
	}
	return true
}

func streamLineIndent(line string) int {
	col := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			col++
		case '\t':
			col += 4 - (col % 4)
		default:
			return col
		}
	}
	return col
}

func stripStreamLeadingSpaces(line string) (indent int, rest string) {
	col := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			col++
		case '\t':
			col += 4 - (col % 4)
		default:
			return col, line[i:]
		}
	}
	return col, ""
}

func parseStreamFenceOpener(line string) (ch byte, count int, ok bool) {
	indent, rest := stripStreamLeadingSpaces(line)
	if indent > 3 || len(rest) < 3 {
		return 0, 0, false
	}
	c := rest[0]
	if c != '`' && c != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(rest) && rest[n] == c {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	info := rest[n:]
	// CommonMark: backtick fence info strings cannot contain backticks.
	if c == '`' && strings.IndexByte(info, '`') >= 0 {
		return 0, 0, false
	}
	return c, n, true
}

func isStreamClosingFence(line string, fenceChar byte, minLen int) bool {
	indent, rest := stripStreamLeadingSpaces(line)
	if indent > 3 || len(rest) < minLen {
		return false
	}
	n := 0
	for n < len(rest) && rest[n] == fenceChar {
		n++
	}
	if n < minLen {
		return false
	}
	for i := n; i < len(rest); i++ {
		if rest[i] != ' ' && rest[i] != '\t' {
			return false
		}
	}
	return true
}

func isPartialClosingFenceLine(line string, fenceChar byte) bool {
	indent, rest := stripStreamLeadingSpaces(line)
	if indent > 3 || rest == "" {
		return false
	}
	n := 0
	for n < len(rest) && rest[n] == fenceChar {
		n++
	}
	if n == 0 {
		return false
	}
	for i := n; i < len(rest); i++ {
		if rest[i] != ' ' && rest[i] != '\t' {
			return false
		}
	}
	return true
}

func isStreamQuoteLine(line string) bool {
	indent, rest := stripStreamLeadingSpaces(line)
	return indent <= 3 && strings.HasPrefix(rest, ">")
}

func parseStreamListMarker(line string) (ordered bool, indent int, ok bool) {
	ind, rest := stripStreamLeadingSpaces(line)
	if rest == "" {
		return false, 0, false
	}
	switch rest[0] {
	case '-', '+', '*':
		if len(rest) >= 2 && (rest[1] == ' ' || rest[1] == '\t') {
			return false, ind, true
		}
		return false, 0, false
	}
	d := 0
	for d < len(rest) && rest[d] >= '0' && rest[d] <= '9' {
		d++
	}
	if d == 0 || d > 9 || d+1 >= len(rest) {
		return false, 0, false
	}
	if (rest[d] == '.' || rest[d] == ')') && (rest[d+1] == ' ' || rest[d+1] == '\t') {
		return true, ind, true
	}
	return false, 0, false
}

func startsWithPipeCell(line string) bool {
	indent, rest := stripStreamLeadingSpaces(line)
	return indent <= 3 && strings.HasPrefix(rest, "|")
}

func splitPipeTableRowCount(line string) (int, bool) {
	indent, rest := stripStreamLeadingSpaces(line)
	if indent > 3 {
		return 0, false
	}
	rest = strings.TrimSpace(rest)
	if rest == "" || !hasUnescapedPipeOutsideCode(rest) {
		return 0, false
	}
	if strings.HasPrefix(rest, "|") {
		rest = rest[1:]
	}
	if strings.HasSuffix(rest, "|") && !strings.HasSuffix(rest, `\|`) {
		rest = rest[:len(rest)-1]
	}
	cells := 1
	inTicks := 0
	for i := 0; i < len(rest); i++ {
		if rest[i] == '\\' && i+1 < len(rest) {
			i++
			continue
		}
		if rest[i] == '`' {
			t := 1
			for i+t < len(rest) && rest[i+t] == '`' {
				t++
			}
			if inTicks == 0 {
				inTicks = t
			} else if inTicks == t {
				inTicks = 0
			}
			i += t - 1
			continue
		}
		if inTicks == 0 && rest[i] == '|' {
			cells++
		}
	}
	return cells, cells > 0
}

func hasUnescapedPipeOutsideCode(s string) bool {
	inTicks := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '`' {
			t := 1
			for i+t < len(s) && s[i+t] == '`' {
				t++
			}
			if inTicks == 0 {
				inTicks = t
			} else if inTicks == t {
				inTicks = 0
			}
			i += t - 1
			continue
		}
		if inTicks == 0 && s[i] == '|' {
			return true
		}
	}
	return false
}

func isTableDelimiterPrefix(line string) bool {
	indent, rest := stripStreamLeadingSpaces(line)
	if indent > 3 || rest == "" {
		return false
	}
	sawMarker := false
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case ' ', '\t':
		case '|', '-', ':':
			sawMarker = true
		default:
			return false
		}
	}
	return sawMarker
}

func parseTableDelimiterCount(line string) (int, bool) {
	indent, rest := stripStreamLeadingSpaces(line)
	if indent > 3 {
		return 0, false
	}
	rest = strings.TrimSpace(rest)
	if rest == "" || strings.IndexByte(rest, '|') < 0 {
		return 0, false
	}
	if strings.HasPrefix(rest, "|") {
		rest = rest[1:]
	}
	if strings.HasSuffix(rest, "|") {
		rest = rest[:len(rest)-1]
	}
	parts := strings.Split(rest, "|")
	if len(parts) == 0 {
		return 0, false
	}
	for _, p := range parts {
		cell := strings.TrimSpace(p)
		if cell == "" {
			return 0, false
		}
		if strings.HasPrefix(cell, ":") {
			cell = cell[1:]
		}
		if strings.HasSuffix(cell, ":") {
			cell = cell[:len(cell)-1]
		}
		if len(cell) == 0 {
			return 0, false
		}
		for i := 0; i < len(cell); i++ {
			if cell[i] != '-' {
				return 0, false
			}
		}
	}
	return len(parts), true
}

func isValidGFMTableSegment(seg []string) bool {
	if len(seg) < 2 {
		return false
	}
	hdrCols, ok := splitPipeTableRowCount(seg[0])
	if !ok || hdrCols == 0 {
		return false
	}
	delimCols, ok := parseTableDelimiterCount(seg[1])
	if !ok || delimCols != hdrCols {
		return false
	}
	for i := 2; i < len(seg); i++ {
		if _, ok := splitPipeTableRowCount(seg[i]); !ok {
			return false
		}
	}
	return true
}

// stripTrailingHalfLink rewrites an unclosed trailing [label](url_prefix or ![alt](url_prefix outside inline code spans
// into label (or alt) so raw half-typed URLs never flash or cause line-wrap jumps mid-stream.
func stripTrailingHalfLink(line string) string {
	n := len(line)
	for i := 0; i < n; {
		if line[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		// Skip closed inline code spans (`...`); if an inline code span is still unclosed at EOL, touch nothing.
		if line[i] == '`' {
			ticks := 1
			for i+ticks < n && line[i+ticks] == '`' {
				ticks++
			}
			j := i + ticks
			closed := false
			for j < n {
				if line[j] == '`' {
					run := 1
					for j+run < n && line[j+run] == '`' {
						run++
					}
					if run == ticks {
						i = j + run
						closed = true
						break
					}
					j += run
					continue
				}
				j++
			}
			if !closed {
				return line
			}
			continue
		}

		if line[i] == '[' {
			closeBracket := findMatchingLinkBracket(line, i)
			if closeBracket > i && closeBracket+1 < n && line[closeBracket+1] == '(' {
				closeParen, closed := findClosingLinkDestination(line, closeBracket+1)
				if !closed {
					replaceStart := i
					if i > 0 && line[i-1] == '!' && !(i >= 2 && line[i-2] == '\\') {
						replaceStart = i - 1
					}
					label := line[i+1 : closeBracket]
					return line[:replaceStart] + label
				}
				i = closeParen + 1
				continue
			}
		}
		i++
	}
	return line
}

func findMatchingLinkBracket(s string, openIdx int) int {
	depth := 1
	n := len(s)
	for i := openIdx + 1; i < n; i++ {
		if s[i] == '\\' && i+1 < n {
			i++
			continue
		}
		if s[i] == '`' {
			ticks := 1
			for i+ticks < n && s[i+ticks] == '`' {
				ticks++
			}
			j := i + ticks
			closed := false
			for j < n {
				if s[j] == '`' {
					run := 1
					for j+run < n && s[j+run] == '`' {
						run++
					}
					if run == ticks {
						i = j + run - 1
						closed = true
						break
					}
					j += run
					continue
				}
				j++
			}
			if !closed {
				return -1
			}
			continue
		}
		switch s[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func findClosingLinkDestination(s string, openParenIdx int) (int, bool) {
	depth := 1
	inAngles := false
	n := len(s)
	for i := openParenIdx + 1; i < n; i++ {
		if s[i] == '\\' && i+1 < n {
			i++
			continue
		}
		if i == openParenIdx+1 && s[i] == '<' {
			inAngles = true
			continue
		}
		if inAngles {
			if s[i] == '>' {
				inAngles = false
			}
			continue
		}
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return -1, false
}

// liveMarkdownStream manages incremental block-sealed MarkdownView widgets inside a single column container mounted in
// MessageScroller. Sealed prefix blocks are never SetText-mutated again during append-only streaming, keeping delta
// updates O(active_block) and preserving reader text selection on completed blocks.
type liveMarkdownStream struct {
	ui               *fluidui.UI
	scroller         *fluidui.MessageScroller
	sealed           []*fluidui.MarkdownView
	sealedText       []string
	sealedNormPrefix string
	tail             *fluidui.MarkdownView
}

func mountLiveMarkdownStream(ui *fluidui.UI, scroller *fluidui.MessageScroller, initialRaw string) *liveMarkdownStream {
	s := &liveMarkdownStream{
		ui:       ui,
		scroller: scroller,
	}
	s.Update(initialRaw, false)
	return s
}

func newStreamMarkdownElement(text string, out **fluidui.MarkdownView) fluidui.Element {
	pad := fluidui.Edges{Top: 2, Right: 8, Bottom: 2, Left: 8}
	id := fmt.Sprintf("stream-md-%d", liveStreamWidgetSeq.Add(1))
	return fluidui.NewMarkdownView(fluidui.MarkdownViewOptions{
		Text:       text,
		AutoHeight: true,
		Padding:    &pad,
	}).ID(id).Into(out)
}

func (s *liveMarkdownStream) Update(raw string, finalize bool) {
	if s == nil || s.ui == nil {
		return
	}
	norm := normalizeStreamingSource(raw)

	// Fast O(tail) append-only path: when norm extends s.sealedNormPrefix (all sealed blocks ended at a clean zero-state
	// boundary), only scan the unsealed suffix rather than re-splitting the entire transcript reply from byte 0.
	if s.sealedNormPrefix != "" && strings.HasPrefix(norm, s.sealedNormPrefix) {
		sub := norm[len(s.sealedNormPrefix):]
		newBlocks, tailRaw := SplitStreamingMarkdownBlocks(sub)
		if len(newBlocks) > 0 && strings.HasSuffix(sub, tailRaw) {
			s.sealedNormPrefix += sub[:len(sub)-len(tailRaw)]
		}
		s.promoteAndRenderTail(newBlocks, tailRaw, finalize)
		return
	}

	blocks, tailRaw := SplitStreamingMarkdownBlocks(norm)

	// Reconcile any earlier sealed block only if stream text actually revised an earlier paragraph.
	common := min(len(blocks), len(s.sealed))
	for i := 0; i < common; i++ {
		if s.sealedText[i] != blocks[i] {
			_ = s.sealed[i].SetText(blocks[i])
			s.sealedText[i] = blocks[i]
		}
	}
	if len(blocks) < len(s.sealed) {
		for i := len(blocks); i < len(s.sealed); i++ {
			if r := s.sealed[i].Root(); r != nil {
				_ = s.ui.RemoveTree(r.ID)
			}
		}
		s.sealed = s.sealed[:len(blocks)]
		s.sealedText = s.sealedText[:len(blocks)]
	}

	if len(blocks) > 0 && strings.HasSuffix(norm, tailRaw) {
		s.sealedNormPrefix = norm[:len(norm)-len(tailRaw)]
	} else {
		s.sealedNormPrefix = ""
	}
	s.promoteAndRenderTail(blocks[len(s.sealed):], tailRaw, finalize)
}

func (s *liveMarkdownStream) promoteAndRenderTail(newBlocks []string, tailRaw string, finalize bool) {
	// Promote newly sealed blocks: the first promotion freezes s.tail in place without recreating its widget; any extra
	// blocks arriving in the same coalesced delta append before a fresh tail is mounted.
	for _, blk := range newBlocks {
		if s.tail != nil {
			if s.tail.Text() != blk {
				_ = s.tail.SetText(blk)
			}
			s.sealed = append(s.sealed, s.tail)
			s.sealedText = append(s.sealedText, blk)
			s.tail = nil
		} else {
			var view *fluidui.MarkdownView
			_ = s.scroller.Append(newStreamMarkdownElement(blk, &view))
			if view != nil {
				s.sealed = append(s.sealed, view)
				s.sealedText = append(s.sealedText, blk)
			}
		}
	}

	var display string
	if finalize {
		display = strings.Trim(normalizeStreamingSource(tailRaw), "\n")
	} else {
		display = StabilizeStreamingMarkdown(tailRaw)
	}

	if display == "" && len(s.sealed) > 0 {
		if s.tail != nil {
			if finalize {
				if r := s.tail.Root(); r != nil {
					_ = s.ui.RemoveTree(r.ID)
				}
				s.tail = nil
			} else if s.tail.Text() != "" {
				_ = s.tail.SetText("")
			}
		}
		return
	}

	if s.tail == nil {
		var tailView *fluidui.MarkdownView
		_ = s.scroller.Append(newStreamMarkdownElement(display, &tailView))
		s.tail = tailView
	} else if s.tail.Text() != display {
		_ = s.tail.SetText(display)
	}
}
