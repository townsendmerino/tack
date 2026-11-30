package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/proto"
)

// tier1Run is one run read against C14 §20.2's tier-1 criterion (e1-calibration-preregistration-2026-10-18.md §20):
// the handoff fired with findings and re-read code (not the anchors), a re-read symbol's span overlaps gold, and the
// run then applied an edit whose changed lines overlap gold. The handoff fires only before any change, so every edit
// the run applied comes after it.
type tier1Run struct {
	Fired       bool   `json:"fired"`
	Fallback    bool   `json:"fallback"`
	NamedGold   bool   `json:"named_gold"`
	EditedGold  bool   `json:"edited_gold"`
	FirePrompt  int    `json:"fire_prompt"`  // the compaction's Prompt: the last prompt before the handoff
	AskPrompt   int    `json:"ask_prompt"`   // the findings request's prompt (request 0)
	AskOutput   int    `json:"ask_output"`   // its reply tokens
	AfterPrompt int    `json:"after_prompt"` // the first request after the handoff
	Symbols     string `json:"symbols"`      // the re-read headers
}

func (r tier1Run) meets() bool { return r.Fired && !r.Fallback && r.NamedGold && r.EditedGold }

// codeHeaderRe is a re-read symbol's header in the handoff message: "path:start-end name".
var codeHeaderRe = regexp.MustCompile(`(?m)^(\S+):(\d+)-(\d+) (\S+)$`)

// readTier1 reads a run's events for the handoff and scores its re-read spans and edits against gold.
func readTier1(eventsPath string, base map[string]string, gold []pilot.LineSpan) (tier1Run, error) {
	var r tier1Run
	f, err := os.Open(eventsPath)
	if err != nil {
		return r, err
	}
	defer f.Close()
	handoffReq := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var ev proto.Event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch p := v.(type) {
		case proto.Compaction:
			if p.Trigger != loop.HandoffTrigger || r.Fired {
				continue
			}
			r.Fired, r.FirePrompt, handoffReq = true, p.Prompt, p.Request
			code, ok := strings.CutPrefix(p.Summary[max(strings.Index(p.Summary, "## Current code"), 0):], "## Current code")
			r.Fallback = !ok || !strings.Contains(p.Summary, "## Findings")
			var hs []string
			for _, m := range codeHeaderRe.FindAllStringSubmatch(code, -1) {
				hs = append(hs, m[0])
				s, _ := strconv.Atoi(m[2])
				e, _ := strconv.Atoi(m[3])
				if overlaps(gold, m[1], s, e) {
					r.NamedGold = true
				}
			}
			r.Symbols = strings.Join(hs, "; ")
		case proto.Usage:
			switch {
			case p.Request == 0 && r.AskPrompt == 0 && !r.Fired:
				r.AskPrompt, r.AskOutput = p.Prompt, p.Output
			case r.Fired && p.Request == handoffReq && r.AfterPrompt == 0:
				r.AfterPrompt = p.Prompt
			}
		}
	}
	if err := sc.Err(); err != nil {
		return r, err
	}
	m, err := pilot.ScoreContext(eventsPath, base, gold, false)
	if err != nil {
		return r, err
	}
	r.EditedGold = m.UsedLines > 0 && m.EditLoc > 0
	return r, nil
}

func overlaps(spans []pilot.LineSpan, file string, start, end int) bool {
	for _, s := range spans {
		if s.File == file && s.Start <= end && start <= s.End {
			return true
		}
	}
	return false
}

// reportTier1 prints each run and the criterion: at least 2 of the runs meet it.
func reportTier1(w io.Writer, names []string, runs []tier1Run, passes []bool) int {
	met := 0
	fmt.Fprintln(w, "run | pass | fired | fallback | named gold | edited gold | meets | fire prompt | ask prompt | ask output | after prompt | re-read")
	for i, r := range runs {
		if r.meets() {
			met++
		}
		fmt.Fprintf(w, "%s | %v | %v | %v | %v | %v | %v | %d | %d | %d | %d | %s\n", names[i], passes[i], r.Fired, r.Fallback,
			r.NamedGold, r.EditedGold, r.meets(), r.FirePrompt, r.AskPrompt, r.AskOutput, r.AfterPrompt, r.Symbols)
	}
	fmt.Fprintf(w, "tier 1: %d of %d runs meet the criterion (need 2)\n", met, len(runs))
	return met
}
