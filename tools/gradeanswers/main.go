// Command gradeanswers grades the answers of a tools/drivesessions run for the model screen
// (docs/measurements/model-screen-preregistration-2026-12-08.md, "Measure"): per conversation, how many prompts were
// answered, and of the code names the answers put in inline backticks, how many occur in the conversation's repository
// at its pinned revision. It reads only the run's manifest.json, each session's events.jsonl and the repositories; it
// never sees which model wrote an answer.
//
// Usage:
//
//	go run ./tools/gradeanswers -manifest RUN/manifest.json [-unscored conv:n,…] [-json OUT.json]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/townsendmerino/tack/tools/gate"
)

func main() {
	manifest := flag.String("manifest", "", "a tools/drivesessions run's manifest.json")
	jsonOut := flag.String("json", "", "write the grades as JSON here")
	unscored := flag.String("unscored", "", "prompts answered but not graded, as conversation:number,…, numbers from 1 (a plan's new names)")
	flag.Parse()
	skip, err := parseUnscored(*unscored)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gradeanswers:", err)
		os.Exit(2)
	}
	cells, grades, err := run(*manifest, skip)
	if err != nil {
		cells = append(cells, gate.Cell{Name: "setup", Outcome: gate.Inconclusive, Detail: err.Error()})
	}
	if *jsonOut != "" && err == nil {
		b, _ := json.MarshalIndent(grades, "", "  ")
		if werr := os.WriteFile(*jsonOut, append(b, '\n'), 0o644); werr != nil {
			cells = append(cells, gate.Cell{Name: "json", Outcome: gate.Inconclusive, Detail: werr.Error()})
		}
	}
	os.Exit(gate.Print(os.Stdout, "gradeanswers", cells).Exit)
}

// parseUnscored reads -unscored: "name:n,name:m" into the prompt numbers per conversation.
func parseUnscored(s string) (map[string]map[int]bool, error) {
	out := map[string]map[int]bool{}
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		name, num, ok := strings.Cut(item, ":")
		n, err := strconv.Atoi(num)
		if !ok || err != nil || n < 1 || name == "" {
			return nil, fmt.Errorf("-unscored: %q is not conversation:number", item)
		}
		if out[name] == nil {
			out[name] = map[int]bool{}
		}
		out[name][n] = true
	}
	return out, nil
}

// run grades every conversation of the manifest, one cell each and a total. A conversation unscored names that the
// manifest lacks is an error, so a misspelled name cannot grade a plan's answer.
func run(manifestPath string, unscored map[string]map[int]bool) ([]gate.Cell, []grade, error) {
	if manifestPath == "" {
		return nil, nil, fmt.Errorf("-manifest is required")
	}
	b, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, nil, err
	}
	var m struct {
		Conversations []conv `json:"conversations"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", manifestPath, err)
	}
	if len(m.Conversations) == 0 {
		return nil, nil, fmt.Errorf("%s names no conversations", manifestPath)
	}
	for name := range unscored {
		if !slices.ContainsFunc(m.Conversations, func(c conv) bool { return c.Name == name }) {
			return nil, nil, fmt.Errorf("-unscored names %q, which the manifest lacks", name)
		}
	}
	var cells []gate.Cell
	var grades []grade
	total := grade{Name: "total"}
	for _, c := range m.Conversations {
		r, err := openRepo(c.Repo, c.Rev)
		if err != nil {
			return cells, grades, err
		}
		g, err := gradeConversation(c.Name, c.Events, r, unscored[c.Name])
		if err != nil {
			return cells, grades, fmt.Errorf("%s: %w", c.Name, err)
		}
		g.Prompts = max(g.Prompts, c.Scripted) // a prompt never sent is not answered
		grades = append(grades, g)
		cells = append(cells, cellOf(g))
		total.Prompts += g.Prompts
		total.Answered += g.Answered
		total.Spans += g.Spans
		total.Grounded += g.Grounded
	}
	return append(cells, cellOf(total)), grades, nil
}

// conv is one conversation of a drivesessions manifest.
type conv struct {
	Name   string `json:"name"`
	Repo   string `json:"repo"`
	Rev    string `json:"rev"`
	Events string `json:"events"`
	// Scripted is the prompts the suite gives the conversation; a manifest older than the field has 0, and then the
	// prompts sent are the count.
	Scripted int `json:"scripted"`
}

func cellOf(g grade) gate.Cell {
	rate := "n/a"
	if g.Spans > 0 {
		rate = fmt.Sprintf("%.1f%%", 100*float64(g.Grounded)/float64(g.Spans))
	}
	c := gate.Cell{Name: g.Name, Outcome: gate.OK, Fields: []gate.Field{gate.F("answered", fmt.Sprintf("%d/%d", g.Answered, g.Prompts)),
		gate.F("grounded", fmt.Sprintf("%d/%d", g.Grounded, g.Spans)), gate.F("rate", rate)}}
	if len(g.Ungrounded) > 0 {
		c.Detail = fmt.Sprintf("not found: %q", g.Ungrounded)
	}
	return c
}
