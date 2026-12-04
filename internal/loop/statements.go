package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
)

// The summarizer by statements (Config.SummaryStatements; DESIGN §7.6; ADR-012). Each summarizer call is shown the
// previous body with its lines numbered and answers with the lines to add, change or end, and code edits the body: a line
// no statement names stays, byte for byte. Summarize, which has the model write the whole body again, loses the lines a
// reply leaves out (docs/measurements/m0-summary-lines-2026-12-03.md).

const (
	// statementsTool is the one tool a statements call can make, and must.
	statementsTool = "update_summary"
	// summaryBodyMax is the body's limit in bytes: past it the oldest lines under summaryDropFirst go.
	summaryBodyMax = 6000
	// statementQuoteMin is the shortest quote that counts as evidence: a shorter one is found in almost any text.
	statementQuoteMin = 10
)

// summaryDropFirst are the headings whose lines the limit may drop, the first one's before the next's.
var summaryDropFirst = []string{"Done", "Files"}

// quotedHeadings are the headings whose lines are changed or ended only with a quote from the turns just read.
var quotedHeadings = []string{"Constraints", "Decisions"}

// statementsSystem is the statements call's fixed system prompt: like summarySystem, it carries nothing per session. It asks
// for each heading's lines by name: asked only for what changed, a model adds a line or two and leaves the rest unsaid.
var statementsSystem = "You keep the running summary of a coding session between a user and an assistant that uses tools. " +
	"The turns you are shown are then deleted, and the assistant goes on with only the summary: what it does not say is lost. " +
	"You are given the summary so far, its lines numbered, and the next turns. Call " + statementsTool + " once. " +
	"\"add\" a line for every fact the assistant will need: under Done, each edit made, command run and its result; under Files, each " +
	"file read or changed and what matters in it; under Decisions, each choice and why; under Constraints, each rule or limit " +
	"found; under In progress, what it is doing now; under Next steps, each thing still to do. Most turns need several lines. " +
	"\"change\" a line only to correct what it says of the same thing: the old text is gone, so a new fact is an add, never a change. " +
	"\"end\" a line that no longer holds. When a next step is done, end it and add what was done under Done; never change it into that. " +
	"Every line you do not name is kept as it is, so never repeat one. An empty list means no such change. The headings are " +
	strings.Join(SummaryHeadings, ", ") + ". To change or end a line under " + strings.Join(quotedHeadings, " or ") +
	", \"quote\" the words of the next turns that show it, exactly; elsewhere \"quote\" is \"\". " +
	"Each line is one sentence, without a number. Copy file paths, names, commands and error text exactly."

// statementsSchema is update_summary's input. Every key is required, so a grammar-checked call always has all of them.
var statementsSchema = func() json.RawMessage {
	headings, err := json.Marshal(SummaryHeadings)
	if err != nil {
		panic(err)
	}
	return json.RawMessage(`{"type":"object","properties":{` +
		`"add":{"type":"array","items":{"type":"object","properties":{"heading":{"type":"string","enum":` + string(headings) + `},"text":{"type":"string"}},"required":["heading","text"],"additionalProperties":false}},` +
		`"change":{"type":"array","items":{"type":"object","properties":{"line":{"type":"integer"},"quote":{"type":"string"},"text":{"type":"string"}},"required":["line","quote","text"],"additionalProperties":false}},` +
		`"end":{"type":"array","items":{"type":"object","properties":{"line":{"type":"integer"},"quote":{"type":"string"}},"required":["line","quote"],"additionalProperties":false}}` +
		`},"required":["add","change","end"],"additionalProperties":false}`)
}()

// statements is one update_summary call's input.
type statements struct {
	Add []struct {
		Heading string `json:"heading"`
		Text    string `json:"text"`
	} `json:"add"`
	Change []struct {
		Line  int    `json:"line"`
		Quote string `json:"quote"`
		Text  string `json:"text"`
	} `json:"change"`
	End []struct {
		Line  int    `json:"line"`
		Quote string `json:"quote"`
	} `json:"end"`
}

// StatementCounts is what became of a summary's statements.
type StatementCounts struct {
	Added, Changed, Ended int
	// Dropped is the statements not applied: a line or heading that does not exist, a line already changed or ended, no
	// text, a line the body already has, or a missing or wrong quote where one is needed.
	Dropped int
	// Unseen is the added and changed lines, applied all the same, that name a path or symbol found in neither the turns
	// read nor the body before.
	Unseen int
	// Evicted is the lines summaryBodyMax dropped.
	Evicted int
}

// SummarizeStatements is Summarize with each call answering in statements. A call that fails ends it with the body as the
// calls before it left it, so what they recorded is kept.
func SummarizeStatements(ctx context.Context, send SummarySend, model string, prior, stretch []proto.Event, previous string) Summary {
	all := slices.Concat(prior, stretch)
	body := previous
	var n StatementCounts
	end := func(reason string) Summary {
		return Summary{Text: summaryText(all, body), Body: body, FellBack: reason != "", Reason: reason, Statements: n}
	}
	if model == "" {
		return end(noSummaryModel)
	}
	for i, chunk := range summaryChunks(stretch) {
		resp, err := send(ctx, statementsRequest(model, body, chunk))
		if err != nil {
			return end(fmt.Sprintf("chunk %d: %v", i+1, err))
		}
		st, err := statementsOf(resp)
		if err != nil {
			return end(fmt.Sprintf("chunk %d: %v", i+1, err))
		}
		body = st.apply(body, chunk, &n)
	}
	return end("")
}

// statementsRequest asks model what chunk changes in body.
func statementsRequest(model, body, chunk string) server.Request {
	msg := "Summary so far:\n\n" + parseBody(body).numbered() + "\n\nNext turns:\n\n" + chunk +
		"\n\nCall " + statementsTool + " now with what these turns add, change or end. Lines you do not name are kept."
	return server.Request{Model: model, System: statementsSystem, MaxTokens: summaryMaxTokens, ToolChoice: "any",
		Tools:    []server.Tool{{Name: statementsTool, Description: "Record what the next turns change in the summary.", InputSchema: statementsSchema}},
		Messages: []server.Message{{Role: server.User, Content: []server.Block{server.TextBlock(msg)}}}}
}

// statementsOf is the reply's update_summary call.
func statementsOf(resp *server.Response) (statements, error) {
	for _, b := range resp.Content {
		if b.Type != "tool_use" || b.Name != statementsTool {
			continue
		}
		var st statements
		if err := json.Unmarshal(b.Input, &st); err != nil {
			return statements{}, fmt.Errorf("the reply's statements: %w", err)
		}
		return st, nil
	}
	if resp.StopReason == "max_tokens" {
		return statements{}, errors.New("the reply was cut off before its statements ended")
	}
	return statements{}, errors.New("the reply has no " + statementsTool + " call")
}

// apply is body with st's statements made, chunk being the turns they were read from, and counts them in n. Line numbers
// are body's as it was shown, whatever the statements before did. With nothing applied it is body itself.
func (st statements) apply(body, chunk string, n *StatementCounts) string {
	p := parseBody(body)
	before := *n
	named := map[int]bool{} // the lines a statement has changed or ended
	// allowed says whether a statement may change or end line, given its quote.
	allowed := func(line int, quote string) bool {
		if line < 1 || line > len(p) || named[line] {
			return false
		}
		return !slices.Contains(quotedHeadings, p[line-1].heading) || quotes(chunk, quote)
	}
	unseen := func(text string) {
		if namesUnseen(text, chunk+"\n"+body) {
			n.Unseen++
		}
	}
	for _, c := range st.Change {
		text := statementLine(c.Text)
		if text == "" || p.has(text) || !allowed(c.Line, c.Quote) {
			n.Dropped++
			continue
		}
		unseen(text)
		named[c.Line], p[c.Line-1].text = true, text
		n.Changed++
	}
	ended := map[int]bool{}
	for _, e := range st.End {
		if !allowed(e.Line, e.Quote) || p[e.Line-1].heading == "Goal" {
			n.Dropped++
			continue
		}
		named[e.Line], ended[e.Line] = true, true
		n.Ended++
	}
	var kept bodyLines
	for i, l := range p {
		if !ended[i+1] {
			kept = append(kept, l)
		}
	}
	for _, a := range st.Add {
		text := statementLine(a.Text)
		if text == "" || !slices.Contains(SummaryHeadings, a.Heading) || kept.has(text) {
			n.Dropped++
			continue
		}
		unseen(text)
		kept = append(kept, bodyLine{a.Heading, text})
		n.Added++
	}
	if n.Added == before.Added && n.Changed == before.Changed && n.Ended == before.Ended {
		return body
	}
	kept, evicted := kept.fit(summaryBodyMax)
	n.Evicted += evicted
	return kept.String()
}

// bodyLine is one line of a summary's body and the heading it is under.
type bodyLine struct{ heading, text string }

// bodyLines is a summary's body as lines, numbered from 1 in this order: a body's own, which is by heading.
type bodyLines []bodyLine

// parseBody is body's lines under its headings, without blank lines and "(none)". A body the summarizer wrote whole, in a
// session that had statements turned on later, parses the same way.
func parseBody(body string) bodyLines {
	var p bodyLines
	heading := ""
	for l := range strings.SplitSeq(body, "\n") {
		if h, ok := strings.CutPrefix(strings.TrimRight(l, " \t\r"), "## "); ok {
			if i := slices.IndexFunc(SummaryHeadings, func(s string) bool { return strings.EqualFold(s, strings.TrimSpace(h)) }); i >= 0 {
				heading = SummaryHeadings[i]
				continue
			}
		}
		if t := strings.TrimSpace(l); heading != "" && t != "" && !strings.EqualFold(t, "(none)") {
			p = append(p, bodyLine{heading, l})
		}
	}
	return p
}

// render is the body, each line under its heading written by line, which is given its number.
func (p bodyLines) render(line func(n int, text string) string) string {
	var b strings.Builder
	for _, h := range SummaryHeadings {
		b.WriteString("## " + h + "\n")
		none := true
		for i, l := range p {
			if l.heading == h {
				b.WriteString(line(i+1, l.text) + "\n")
				none = false
			}
		}
		if none {
			b.WriteString("(none)\n")
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// String is the body as a summary has it.
func (p bodyLines) String() string { return p.render(func(_ int, text string) string { return text }) }

// numbered is the body as a statements call is shown it.
func (p bodyLines) numbered() string {
	return p.render(func(n int, text string) string { return strconv.Itoa(n) + ": " + text })
}

// has reports whether p has text as a line, under any heading, whitespace and list marks aside.
func (p bodyLines) has(text string) bool {
	return slices.ContainsFunc(p, func(l bodyLine) bool { return statementLine(l.text) == text })
}

// fit is p with the oldest lines under summaryDropFirst dropped until it is at most limit bytes, and how many went. With
// none of those left, p stays over the limit.
func (p bodyLines) fit(limit int) (bodyLines, int) {
	dropped := 0
	for _, h := range summaryDropFirst {
		for len(p.String()) > limit {
			i := slices.IndexFunc(p, func(l bodyLine) bool { return l.heading == h })
			if i < 0 {
				break
			}
			p = slices.Delete(p, i, i+1)
			dropped++
		}
	}
	return p, dropped
}

// shownNumber is a line's number as numbered writes it, which a reply can copy into its text.
var shownNumber = regexp.MustCompile(`^\d+: `)

// statementLine is a statement's text as one body line, a "- " item, or "" when it has none.
func statementLine(text string) string {
	t := strings.Join(strings.Fields(text), " ")
	for _, mark := range []string{"- ", "* "} {
		t = strings.TrimPrefix(t, mark)
	}
	t = shownNumber.ReplaceAllString(t, "")
	if t == "" || t == "-" || t == "*" || strings.EqualFold(t, "(none)") {
		return ""
	}
	return "- " + t
}

// quotes reports whether quote is in turns word for word, however either is wrapped.
func quotes(turns, quote string) bool {
	q := strings.Join(strings.Fields(quote), " ")
	return len(q) >= statementQuoteMin && strings.Contains(strings.Join(strings.Fields(turns), " "), q)
}

// namesUnseen reports whether text names a path or a symbol, as the anchor list finds them, that seen lacks.
func namesUnseen(text, seen string) bool {
	return slices.ContainsFunc(append(anchorPath.FindAllString(text, -1), anchorSymbol.FindAllString(text, -1)...),
		func(a string) bool { return !strings.Contains(seen, a) })
}
