package trace

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
)

// TestSummarizeAndFormatHTML: verifies Summarize's wall-time split, prefix-loss count and peak prompt, and verifies
// FormatHTML produces a self-contained HTML document with no external URLs.
func TestSummarizeAndFormatHTML(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	r1Reused, r1Prefill := 200, 300
	r2Reused, r2Prefill := 0, 900
	evs := []proto.Event{
		ev(t, 1, t0, proto.EvSessionCreated, proto.SessionCreated{Workspace: "/repo", Model: "qwen3-8b", Mode: proto.ModeAsk}),
		ev(t, 2, t0.Add(10*time.Millisecond), proto.EvUserMessage, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("fix <bug>")}}),
		ev(t, 3, t0.Add(20*time.Millisecond), proto.EvRequestSent, proto.RequestSent{Request: 1}),
		ev(t, 4, t0.Add(320*time.Millisecond), proto.EvUsage, proto.Usage{Request: 1, Server: "local", Prompt: 500, Reused: &r1Reused, Prefilled: &r1Prefill, Output: 20, WallMS: 300}),
		ev(t, 5, t0.Add(330*time.Millisecond), proto.EvToolCall, proto.ToolCall{ID: "t1", Name: "bash"}),
		ev(t, 6, t0.Add(340*time.Millisecond), proto.EvPermissionRequested, proto.PermissionRequested{ID: "t1", Tool: "bash"}),
		ev(t, 7, t0.Add(540*time.Millisecond), proto.EvPermissionResolved, proto.PermissionResolved{ID: "t1", Decision: proto.DecisionAllow, By: proto.DecidedByUser}),
		ev(t, 8, t0.Add(550*time.Millisecond), proto.EvToolStarted, proto.ToolStarted{ID: "t1"}),
		ev(t, 9, t0.Add(650*time.Millisecond), proto.EvToolFinished, proto.ToolFinished{ID: "t1", Outcome: proto.OutcomeOK}),
		ev(t, 10, t0.Add(660*time.Millisecond), proto.EvRequestSent, proto.RequestSent{Request: 2}),
		ev(t, 11, t0.Add(960*time.Millisecond), proto.EvUsage, proto.Usage{Request: 2, Server: "local", Prompt: 900, Reused: &r2Reused, Prefilled: &r2Prefill, Output: 10, WallMS: 300}),
		ev(t, 12, t0.Add(1010*time.Millisecond), proto.EvTurnEnd, proto.TurnEnd{StopReason: proto.StopWindowFull}),
	}
	tr := Build("s_html0000000000000000000000", evs, nil)
	sum := Summarize(tr)
	if sum.TotalMS != 1000 || sum.ModelMS != 600 || sum.ToolMS != 100 || sum.PermWaitMS != 200 || sum.OtherMS != 100 {
		t.Fatalf("unexpected wall split: %+v", sum)
	}
	if sum.Requests != 2 || sum.PrefixLosses != 1 || sum.RePrefilledTokens != 900 || sum.PeakPrompt != 900 || sum.WindowFullStops != 1 {
		t.Fatalf("unexpected metrics: %+v", sum)
	}

	var buf bytes.Buffer
	if err := FormatHTML(&buf, tr); err != nil {
		t.Fatal(err)
	}
	doc := buf.String()
	for _, want := range []string{"<!doctype html>", "tack trace s_html0000000000000000000000", "fix &lt;bug&gt;", "prefix lost", "tool bash (ok)"} {
		if !strings.Contains(doc, want) {
			t.Errorf("html missing %q", want)
		}
	}
	if strings.Contains(doc, "http://") || strings.Contains(doc, "https://") {
		t.Fatal("HTML trace must not reference external URLs")
	}
}
