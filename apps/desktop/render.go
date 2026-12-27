package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/wailsapp/wails/v3/pkg/fluidui"
	"github.com/wailsapp/wails/v3/pkg/fluidui/syntax"
)

type RenderCallbacks struct {
	OnApprove  func(seq int64, callID, decision, scope, rule string)
	OnEditRule func(ap *ApprovalState)
}

// RenderTranscriptItem converts one pure TranscriptItem into its retained FluidUI widget tree.
func RenderTranscriptItem(it TranscriptItem, cb RenderCallbacks, outReasoning **fluidui.Reasoning, outMarkdown **fluidui.MarkdownView) fluidui.Element {
	pad := fluidui.Edges{Top: 4, Right: 8, Bottom: 4, Left: 8}

	switch it.Kind {
	case BlockUser:
		author := "you"
		if it.Title == "steer" {
			author = "you (steer)"
		}
		return fluidui.NewMessage(it.Text, fluidui.MessageProps{
			Role:     fluidui.MessageUser,
			Author:   author,
			Initials: "FT",
		})

	case BlockReasoning:
		el := fluidui.NewReasoning(fluidui.ReasoningProps{
			Text:   it.Text,
			Active: it.Streaming,
			Open:   it.Streaming,
		})
		if outReasoning != nil {
			el = el.Into(outReasoning)
		}
		return el

	case BlockWorkGroup:
		rows := make([]fluidui.Element, 0, len(it.Steps))
		anyRunning := false
		anyFailed := false
		for _, st := range it.Steps {
			status := toolStatus(st.Outcome)
			if status == fluidui.ToolCallRunning {
				anyRunning = true
			} else if status == fluidui.ToolCallFailed {
				anyFailed = true
			}
			rows = append(rows, fluidui.NewToolCall(fluidui.ToolCallProps{
				Name:           st.Name,
				Summary:        st.Summary,
				Status:         status,
				Input:          st.Input,
				InputLanguage:  syntax.JSON,
				Output:         st.Output,
				OutputLanguage: syntax.Plain,
			}))
		}
		return fluidui.NewWorkGroup(fluidui.WorkGroupProps{
			Summary: it.Title,
			Active:  anyRunning,
			Failed:  anyFailed,
		}, rows...)

	case BlockDiff:
		diff, err := fluidui.CompareText(context.Background(), it.OldText, it.NewText)
		if err != nil {
			return fluidui.NewText(it.Title, fluidui.TextProps{Weight: 600})
		}
		return fluidui.Card(
			fluidui.FlexRow(
				fluidui.NewStatusDot(fluidui.StatusDotProps{Tone: fluidui.ToneSuccess, Label: "Edited"}),
				fluidui.Text(it.Title).Weight(600),
			).Gap(8),
			fluidui.NewDiffView(fluidui.DiffViewOptions{
				Diff:     diff,
				Language: syntax.ForFilename(it.Path),
				Flex:     &fluidui.FlexStyle{Height: fluidui.Px(165)},
			}),
		).Padding(10).Gap(8)

	case BlockApproval:
		return buildApprovalWidget(it.Approval, cb)

	case BlockTool:
		st := toolStatus(it.Tool.Outcome)
		return fluidui.NewToolCall(fluidui.ToolCallProps{
			Name:           it.Tool.Name,
			Summary:        it.Tool.Summary,
			Status:         st,
			Input:          it.Tool.Input,
			InputLanguage:  syntax.JSON,
			Output:         it.Tool.Output,
			OutputLanguage: syntax.Plain,
			Open:           st == fluidui.ToolCallFailed,
		})

	case BlockNotice:
		return fluidui.Card(
			fluidui.Text(it.Title).FontSize(12).Weight(600),
			fluidui.Text(it.Text).FontSize(12).Muted(),
		).Padding(10).Gap(4)

	default: // BlockAssistant
		el := fluidui.NewMarkdownView(fluidui.MarkdownViewOptions{
			Text:       it.Text,
			AutoHeight: true,
			Padding:    &pad,
		})
		if outMarkdown != nil {
			el = el.Into(outMarkdown)
		}
		return el
	}
}

func buildApprovalWidget(ap *ApprovalState, cb RenderCallbacks) fluidui.Element {
	if ap == nil {
		return fluidui.Text("")
	}
	kind := fluidui.ApprovalPermission
	lang := syntax.JSON
	switch ap.Tool {
	case "bash":
		kind = fluidui.ApprovalCommand
		lang = syntax.Shell
	case "edit", "write":
		kind = fluidui.ApprovalFileChange
		lang = syntax.Plain
	case "read":
		kind = fluidui.ApprovalFileRead
	}
	reason := strings.Join(ap.Reasons, "; ")
	if ap.Decision == "" {
		if len(ap.Rules) > 0 {
			reason += "  [a: allow once · s: session · d: deny · e: edit rule]"
		} else {
			reason += "  [a: allow once · s: session · d: deny]"
		}
	}

	var ctrl *fluidui.ApprovalRequest
	card := fluidui.NewApprovalRequest(fluidui.ApprovalRequestProps{
		Kind:           kind,
		Detail:         ap.Command,
		DetailLanguage: lang,
		Reason:         reason,
		OnDecide: func(value string) {
			if cb.OnApprove == nil {
				return
			}
			low := strings.ToLower(value)
			decision, scope := proto.DecisionDeny, "once"
			if strings.Contains(low, "session") || strings.Contains(low, "always") {
				decision, scope = proto.DecisionAllow, "session"
			} else if strings.Contains(low, "approve") || strings.Contains(low, "allow") {
				decision, scope = proto.DecisionAllow, "once"
			}
			cb.OnApprove(ap.Seq, ap.CallID, decision, scope, "")
		},
	}).Into(&ctrl)

	if ap.Decision != "" && ctrl != nil {
		label := "Declined"
		if ap.Decision == proto.DecisionAllow {
			label = "Approved"
			if ap.Scope == "session" {
				label = "Approved for session"
			}
		}
		ctrl.SetDecision(label, "")
		return card
	}

	if ap.HasDiff && ap.Decision == "" {
		if diff, err := fluidui.CompareText(context.Background(), ap.OldText, ap.NewText); err == nil {
			return fluidui.FlexColumn(
				card,
				fluidui.Card(
					fluidui.NewDiffView(fluidui.DiffViewOptions{
						Diff:     diff,
						Language: syntax.ForFilename(ap.Path),
						Flex:     &fluidui.FlexStyle{Height: fluidui.Px(190)},
					}),
				).Padding(8),
			).Gap(6)
		}
	}

	if len(ap.Rules) > 0 && ap.Decision == "" {
		cp := *ap
		return fluidui.FlexColumn(
			card,
			fluidui.FlexRow(
				fluidui.Button("Edit session rule…").Small().Variant(fluidui.Outline).OnClick(func() {
					if cb.OnEditRule != nil {
						cb.OnEditRule(&cp)
					}
				}),
				fluidui.Text("Rule: "+ap.Rules[0]).FontSize(11).Muted().Truncate(),
			).Gap(8),
		).Gap(4)
	}
	return card
}

func toolStatus(outcome string) fluidui.ToolCallStatus {
	switch outcome {
	case "":
		return fluidui.ToolCallRunning
	case proto.OutcomeOK:
		return fluidui.ToolCallSucceeded
	default:
		return fluidui.ToolCallFailed
	}
}

func BuildContextInspectorRows(f *SessionFold) []fluidui.InspectorRow {
	rows := []fluidui.InspectorRow{
		{
			ID:       "ctx-win-hdr",
			Kind:     fluidui.InspectorHeader,
			Name:     "Window budget",
			Trailing: fmt.Sprintf("%d / %d", f.PromptTokens, f.WindowMax),
		},
	}
	if len(f.Ledger) == 0 {
		rows = append(rows, fluidui.InspectorRow{
			ID:   "ctx-wait",
			Kind: fluidui.InspectorNote,
			Name: "Composition arrives on next request",
		})
	} else {
		for _, k := range SortedLedgerKeys(f.Ledger) {
			tok := f.Ledger[k]
			rows = append(rows, fluidui.InspectorRow{
				ID:       "ctx-k-" + k,
				Kind:     fluidui.InspectorValue,
				Name:     k,
				Value:    fmt.Sprintf("%d tok", tok),
				Trailing: fmt.Sprintf("%.0f%%", 100*float64(tok)/float64(max(f.WindowMax, 1))),
			})
		}
	}

	rows = append(rows,
		fluidui.InspectorRow{ID: "ctx-sp1", Kind: fluidui.InspectorSpacer},
		fluidui.InspectorRow{ID: "ctx-kv-hdr", Kind: fluidui.InspectorHeader, Name: "Prefix reuse"},
	)
	if f.ReusedTokens != nil && f.PromptTokens > 0 {
		pct := 100 * float64(*f.ReusedTokens) / float64(f.PromptTokens)
		rows = append(rows,
			fluidui.InspectorRow{ID: "ctx-reused", Kind: fluidui.InspectorValue, Name: "reused", Value: fmt.Sprintf("%d tok", *f.ReusedTokens), Trailing: fmt.Sprintf("%.1f%%", pct)},
			fluidui.InspectorRow{ID: "ctx-prefill", Kind: fluidui.InspectorValue, Name: "prefilled", Value: fmt.Sprintf("%d tok", max(f.PromptTokens-*f.ReusedTokens, 0))},
		)
	} else {
		rows = append(rows, fluidui.InspectorRow{ID: "ctx-kv-na", Kind: fluidui.InspectorNote, Name: "Unreported by server"})
	}

	if f.Interp != nil {
		rows = append(rows,
			fluidui.InspectorRow{ID: "ctx-sp-int", Kind: fluidui.InspectorSpacer},
			fluidui.InspectorRow{ID: "ctx-int-hdr", Kind: fluidui.InspectorHeader, Name: "Interpretability"},
		)
		if len(f.Interp.Votes) > 0 {
			for idx, vt := range f.Interp.Votes[:min(len(f.Interp.Votes), 3)] {
				rows = append(rows, fluidui.InspectorRow{
					ID:    fmt.Sprintf("ctx-vote-%d", idx),
					Kind:  fluidui.InspectorValue,
					Name:  vt.Tool,
					Value: fmt.Sprintf("p=%.2f", vt.Prob),
				})
			}
		} else if f.Interp.ChosenTool != "" {
			rows = append(rows, fluidui.InspectorRow{
				ID:    "ctx-chosen",
				Kind:  fluidui.InspectorValue,
				Name:  f.Interp.ChosenTool,
				Value: fmt.Sprintf("conf=%.2f", f.Interp.Confidence),
			})
		}
		if f.Interp.TotalLayers > 0 {
			rows = append(rows, fluidui.InspectorRow{
				ID:    "ctx-layers",
				Kind:  fluidui.InspectorValue,
				Name:  "attn layers",
				Value: fmt.Sprintf("%d / %d", f.Interp.AttnLayersCovered, f.Interp.TotalLayers),
			})
		}
	}

	rows = append(rows,
		fluidui.InspectorRow{ID: "ctx-sp2", Kind: fluidui.InspectorSpacer},
		fluidui.InspectorRow{ID: "ctx-st-hdr", Kind: fluidui.InspectorHeader, Name: "Session totals"},
		fluidui.InspectorRow{ID: "ctx-req", Kind: fluidui.InspectorValue, Name: "requests", Value: fmt.Sprintf("%d", f.Requests)},
		fluidui.InspectorRow{ID: "ctx-out", Kind: fluidui.InspectorValue, Name: "output", Value: fmt.Sprintf("%d tok", f.OutputTokens)},
		fluidui.InspectorRow{ID: "ctx-wall", Kind: fluidui.InspectorValue, Name: "model wall", Value: fmt.Sprintf("%.1f s", float64(f.WallMS)/1000)},
		fluidui.InspectorRow{ID: "ctx-comp", Kind: fluidui.InspectorValue, Name: "compactions", Value: fmt.Sprintf("%d", f.Compactions)},
	)
	return rows
}

func BuildChangesInspectorRows(changes []FileChange) []fluidui.InspectorRow {
	rows := []fluidui.InspectorRow{
		{ID: "chg-hdr", Kind: fluidui.InspectorHeader, Name: "Changed files", Trailing: fmt.Sprintf("%d", len(changes))},
	}
	if len(changes) == 0 {
		rows = append(rows, fluidui.InspectorRow{ID: "chg-none", Kind: fluidui.InspectorNote, Name: "No edits or writes yet"})
		return rows
	}
	for i, c := range changes {
		trail := fmt.Sprintf("%d edit", c.Edits)
		if c.Edits != 1 {
			trail += "s"
		}
		if c.New {
			trail += " · new"
		}
		rows = append(rows, fluidui.InspectorRow{
			ID:       fmt.Sprintf("chg-%d", i),
			Kind:     fluidui.InspectorValue,
			Plain:    true,
			Name:     c.Path,
			Trailing: trail,
		})
	}
	return rows
}

func BuildTodosInspectorRows(todos []TodoEntry) []fluidui.InspectorRow {
	rows := []fluidui.InspectorRow{
		{ID: "td-hdr", Kind: fluidui.InspectorHeader, Name: "Task list", Trailing: fmt.Sprintf("%d", len(todos))},
	}
	if len(todos) == 0 {
		rows = append(rows, fluidui.InspectorRow{ID: "td-none", Kind: fluidui.InspectorNote, Name: "No tasks recorded yet"})
		return rows
	}
	marks := map[string]string{"pending": "[ ]", "in_progress": "[>]", "done": "[x]"}
	for i, td := range todos {
		m := marks[td.Status]
		if m == "" {
			m = "[?]"
		}
		rows = append(rows, fluidui.InspectorRow{
			ID:     fmt.Sprintf("td-%d", i),
			Kind:   fluidui.InspectorValue,
			Plain:  true,
			Name:   m + " " + td.Text,
			Strike: td.Status == "done",
			Muted:  td.Status == "done",
		})
	}
	return rows
}

func BuildUsageInspectorRows(usageRows []proto.UsageRow) []fluidui.InspectorRow {
	rows := []fluidui.InspectorRow{
		{ID: "usg-hdr", Kind: fluidui.InspectorHeader, Name: "Daily server usage", Trailing: fmt.Sprintf("%d rows", len(usageRows))},
	}
	if len(usageRows) == 0 {
		rows = append(rows, fluidui.InspectorRow{ID: "usg-none", Kind: fluidui.InspectorNote, Name: "No recorded usage yet"})
		return rows
	}
	for i := len(usageRows) - 1; i >= max(0, len(usageRows)-16); i-- {
		u := usageRows[i]
		trail := fmt.Sprintf("%.1fk out", float64(u.Output)/1000)
		if share, ok := u.ReuseShare(); ok {
			trail = fmt.Sprintf("%.0f%% reuse", 100*share)
		}
		rows = append(rows, fluidui.InspectorRow{
			ID:       fmt.Sprintf("usg-%d", i),
			Kind:     fluidui.InspectorValue,
			Name:     u.Day,
			Value:    fmt.Sprintf("%s (%d req)", u.Server, u.Requests),
			Trailing: trail,
		})
	}
	return rows
}
