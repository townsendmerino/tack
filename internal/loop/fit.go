package loop

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/store"
	"unicode/utf8"
)

// Fitting tool results to the window (Config.FitWindow; calibration pre-registration §4.6).
const (
	// fitMarginTokens is kept free beyond the next reply's max_tokens.
	fitMarginTokens = 512
	// nearlyFullOpen opens the note a result becomes when the window is nearly full: the cliff (Config.CompactAtCliff).
	nearlyFullOpen = "[window nearly full"
	// fitMinBytes is the least room a cut is worth: with less, a result longer than this becomes the nearly-full note.
	fitMinBytes = 1 << 10
	// fitDefaultRate is the bytes per token before a response has reported its prompt.
	fitDefaultRate = 3.0
	// fitRateScale shrinks the measured rate: it is the request's JSON bytes per token, and JSON's escapes and keys
	// inflate it, which would let a result overflow the window (owner, 2026-10-19).
	fitRateScale = 0.85
	// The scaled rate is held to [fitMinRate, fitMaxRate], so an odd usage report cannot open the cap wide.
	fitMinRate, fitMaxRate = 2.0, 6.0
)

// fitRoom is the bytes this response's tool results may take: the window, less the tokens the request and its reply
// used, less the next reply's room (max_tokens, or Config.FitReplyTokens when set, plus fitMarginTokens), at the
// request's own bytes-per-token rate scaled by fitRateScale. ok is false when the server does not say its window.
func (s *Session) fitRoom(u proto.Usage, reqBytes int) (room int, ok bool) {
	w := s.cfg.Source.Window()
	if w <= 0 {
		return 0, false
	}
	rate := fitDefaultRate
	if u.Prompt > 0 && reqBytes > 0 {
		rate = min(max(fitRateScale*float64(reqBytes)/float64(u.Prompt), fitMinRate), fitMaxRate)
	}
	reply := s.conv.MaxTokens
	if s.cfg.FitReplyTokens > 0 {
		reply = s.cfg.FitReplyTokens
	}
	left := w - u.Prompt - u.Output - reply - fitMarginTokens
	return max(0, int(float64(left)*rate)), true
}

// fit is runTool's cap when the window is fitted. reserve is bytes a note added after it will take (run_script's), taken
// off both limits. A result within both MaxResultBytes and room passes whole, as does one under fitMinBytes; a longer one is cut to the smaller of the two, head and tail kept, with a marker saying how much
// was cut and how to narrow it; with less than fitMinBytes of room, it becomes the nearly-full note. Whatever is not
// passed whole is stored, and full holds it for the caller. The outcome stays the tool's: a cut or a note is not a
// failure, so neither counts toward Budget.MaxErrors.
func (s *Session) fit(fin proto.ToolFinished, text string, room, reserve int) (proto.ToolFinished, []byte, error) {
	limit, why := s.cfg.MaxResultBytes-reserve, fmt.Sprintf("over the %d-byte result cap", s.cfg.MaxResultBytes)
	room -= reserve
	if room < limit {
		limit, why = room, "to fit the window"
	}
	if len(text) <= limit || len(text) <= fitMinBytes {
		fin.Result = text
		return fin, nil, nil
	}
	full := []byte(text)
	handle := store.HandleOf(full)
	fin.Truncated, fin.Blob = true, handle
	if limit < fitMinBytes {
		finish := "give your answer now."
		if s.cfg.EditTask {
			finish = "make your last edit and call done."
		}
		fin.Result = fmt.Sprintf(nearlyFullOpen+": this output (%d bytes, %d lines) is not shown. Finish up: %s]",
			len(text), lineCount(text), finish)
		s.cliffNote = true // the cliff: Config.CompactAtCliff compacts before the next request
		return fin, full, nil
	}
	pages := ""
	if _, ok := s.cfg.Tools.Get("read_output"); ok {
		pages = fmt.Sprintf("; read_output with handle %q pages the rest", handle)
	}
	if s.cfg.KeepErrorLines {
		if cut, ok := keepErrorLines(text, limit, func(omitted, omittedLines int) string {
			return fmt.Sprintf("; %d of %d bytes (%d of %d lines) cut %s, lines that look like errors kept; narrow it with grep, or read a line range with offset and limit%s",
				omitted, len(text), omittedLines, lineCount(text), why, pages)
		}); ok {
			fin.Result = cut
			return fin, full, nil
		}
	}
	head, tail := wholeCut(text, limit*3/4, limit/4)
	cutLines := lineCount(text) - lineCount(head) - lineCount(tail)
	fin.Result = head + fmt.Sprintf("\n[… cut %d of %d bytes (%d of %d lines) %s; narrow it with grep, or read a line range with offset and limit%s …]\n",
		len(text)-len(head)-len(tail), len(text), max(0, cutLines), lineCount(text), why, pages) + tail
	return fin, full, nil
}

// wholeCut returns about the first head and last tail bytes of text, each short of a character it would divide. Each cut
// is followed by a marker starting with a newline, so the CR of a CRLF it divides is still a CRLF.
func wholeCut(text string, head, tail int) (string, string) {
	for i := 0; i < utf8.UTFMax-1 && head > 0 && !utf8.RuneStart(text[head]); i++ {
		head--
	}
	start := len(text) - tail
	for i := 0; i < utf8.UTFMax-1 && start < len(text) && !utf8.RuneStart(text[start]); i++ {
		start++
	}
	return text[:head], text[start:]
}

// lineCount is the lines in s, a final line without its newline included.
func lineCount(s string) int {
	n := strings.Count(s, "\n")
	if s != "" && !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// nearWindowShare is the share of the window, in percent, past which a request's estimated prompt is counted before it
// is sent (overWindow).
const nearWindowShare = 90

// noCountBytesPerToken is the conservative bytes-per-token ceiling used when a server has no token-counting endpoint
// (such as an OpenAI-compatible server): above typical prose and code rates so requests that fit are not cut off,
// while requests clearly past the window end as window_full before overflowing the server.
const noCountBytesPerToken = 4.5

// overWindow says whether a request of reqBytes JSON bytes is over window w, so the server would refuse it as too long
// (design review §5.3). Its prompt is first estimated as the last reported prompt (winPrompt) plus the bytes the request
// has grown by since (winBytes), taken at fitMinRate so the trigger errs early. Only an estimate past nearWindowShare of
// w asks the server's count_tokens. When count_tokens succeeds, only that count decides; when the server has no count
// endpoint, a conservative estimated floor at noCountBytesPerToken guards against clearly over-window requests.
func (s *Session) overWindow(ctx context.Context, srv server.Server, w, reqBytes int) bool {
	if s.winPrompt <= 0 || s.winBytes <= 0 || reqBytes <= 0 {
		return false
	}
	est := float64(s.winPrompt) + float64(max(0, reqBytes-s.winBytes))/fitMinRate
	if est*100 < float64(nearWindowShare*w) {
		return false
	}
	n, err := srv.CountTokens(ctx, s.conv.Request())
	if err == nil {
		return n > w
	}
	if ctx.Err() != nil || !noCountEndpoint(err) {
		return false
	}
	floor := float64(s.winPrompt) + float64(reqBytes-s.winBytes)/noCountBytesPerToken
	if reqBytes < s.winBytes {
		floor = float64(s.winPrompt) * float64(reqBytes) / float64(s.winBytes)
	}
	return int(floor) > w
}

func noCountEndpoint(err error) bool {
	if err == nil {
		return false
	}
	if se, ok := errors.AsType[*server.Error](err); ok {
		return se.Status == 404 || se.Status == 405 || se.Status == 501
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "no endpoint to count tokens") || strings.Contains(low, "no count")
}

// promptEstimate is the next request's prompt in tokens, from its JSON size reqBytes, for request.sent's display, from
// the last reported prompt (estPrompt) and its request's size (estBytes): a request that grew since adds its new bytes
// at fitDefaultRate; one a compaction made smaller is that prompt scaled to its size, so the estimate comes down with
// it. Before any report it is all the bytes at fitDefaultRate; 0 when there are no bytes to go on.
func (s *Session) promptEstimate(reqBytes int) int {
	switch {
	case reqBytes <= 0:
		return 0
	case s.estPrompt <= 0 || s.estBytes <= 0:
		return int(float64(reqBytes) / fitDefaultRate)
	case reqBytes < s.estBytes:
		return s.estPrompt * reqBytes / s.estBytes
	}
	return s.estPrompt + int(float64(reqBytes-s.estBytes)/fitDefaultRate)
}

// wireBytes is the size of the body srv would send for req (server.Sizer), recorded in request.sent; 0 when srv cannot say.
// It marshals req once more than Stream does and changes nothing Stream sends.
func wireBytes(srv server.Server, req server.Request) int {
	sz, ok := srv.(server.Sizer)
	if !ok {
		return 0
	}
	n, err := sz.WireBytes(req)
	if err != nil {
		return 0
	}
	return n
}
