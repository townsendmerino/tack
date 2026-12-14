package trace

import (
	"fmt"
	"html"
	"io"
	"strings"
)

// FormatHTML writes a single self-contained HTML waterfall page for tr (proposal-cross-layer-trace, T3.4).
// It loads no external assets and makes no network requests.
func FormatHTML(w io.Writer, tr Trace) error {
	sum := Summarize(tr)
	var b strings.Builder
	b.WriteString("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n")
	fmt.Fprintf(&b, "<title>tack trace %s</title>\n", html.EscapeString(string(tr.Session)))
	b.WriteString(`<style>
:root { color-scheme: light dark; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 13px; }
body { margin: 20px; line-height: 1.5; max-width: 1100px; }
h1 { font-size: 16px; margin: 0 0 8px; }
.meta { opacity: .75; margin-bottom: 14px; }
.cards { display: flex; flex-wrap: wrap; gap: 10px; margin-bottom: 18px; }
.card { border: 1px solid color-mix(in srgb, currentColor 20%, transparent); border-radius: 6px; padding: 6px 10px; }
.card .k { font-size: 11px; opacity: .7; display: block; }
.card .v { font-weight: 600; }
.turn { border: 1px solid color-mix(in srgb, currentColor 18%, transparent); border-radius: 8px; padding: 10px 12px; margin-bottom: 12px; }
.turn-head { font-weight: 600; margin-bottom: 6px; }
.row { display: grid; grid-template-columns: 240px 1fr 220px; gap: 10px; align-items: center; padding: 2px 0; }
.bar-wrap { background: color-mix(in srgb, currentColor 8%, transparent); height: 12px; border-radius: 4px; overflow: hidden; }
.bar { height: 100%; border-radius: 4px; min-width: 2px; }
.bar.req { background: #3b82f6; }
.bar.tool { background: #10b981; }
.bar.perm { background: #f59e0b; }
.bar.compact { background: #8b5cf6; }
.badge { display: inline-block; padding: 0 5px; border-radius: 4px; font-size: 11px; background: #ef4444; color: #fff; margin-left: 4px; }
.indent { padding-left: 18px; }
.right { text-align: right; opacity: .85; }
</style>
</head>
<body>
`)
	fmt.Fprintf(&b, "<h1>tack trace %s</h1>\n", html.EscapeString(string(tr.Session)))
	fmt.Fprintf(&b, "<div class=\"meta\">workspace: %s · model: %s · %d turns</div>\n",
		html.EscapeString(tr.Workspace), html.EscapeString(tr.Model), len(tr.Turns))
	b.WriteString("<div class=\"cards\">\n")
	writeCard(&b, "total", fmtMS(sum.TotalMS))
	writeCard(&b, "model", fmtMS(sum.ModelMS))
	writeCard(&b, "tools", fmtMS(sum.ToolMS))
	writeCard(&b, "perm wait", fmtMS(sum.PermWaitMS))
	writeCard(&b, "requests", fmt.Sprintf("%d", sum.Requests))
	writeCard(&b, "peak prompt", fmt.Sprintf("%d tok", sum.PeakPrompt))
	writeCard(&b, "prefix losses", fmt.Sprintf("%d (%d tok)", sum.PrefixLosses, sum.RePrefilledTokens))
	writeCard(&b, "compactions", fmt.Sprintf("%d", sum.Compactions))
	b.WriteString("</div>\n")

	scale := max(int64(1), sum.TotalMS)
	for _, t := range tr.Turns {
		b.WriteString("<div class=\"turn\">\n")
		fmt.Fprintf(&b, "<div class=\"turn-head\">turn %d [seq %d] %s · %s · %s</div>\n",
			t.Index, t.Seq, html.EscapeString(t.Prompt), html.EscapeString(t.StopReason), fmtMS(t.WallMS))
		for _, c := range t.Compactions {
			fmt.Fprintf(&b, "<div class=\"row\"><div>compact [seq %d] %s</div><div class=\"bar-wrap\"><div class=\"bar compact\" style=\"width:100%%\"></div></div><div class=\"right\">%d/%d tok · -%dB</div></div>\n",
				c.Seq, html.EscapeString(c.Trigger), c.Prompt, c.Window, c.SavedBytes)
		}
		for _, r := range t.Requests {
			pct := min(100.0, float64(r.WallMS)*100.0/float64(scale))
			label := fmt.Sprintf("req %d [seq %d]", r.Index, r.Seq)
			if r.Index == 0 {
				label = fmt.Sprintf("summarize [seq %d]", r.Seq)
			}
			badge := ""
			if r.PrefixLost {
				badge = `<span class="badge">prefix lost</span>`
			}
			fmt.Fprintf(&b, "<div class=\"row\"><div>%s%s</div><div class=\"bar-wrap\"><div class=\"bar req\" style=\"width:%.1f%%\"></div></div><div class=\"right\">%d tok · out %d · %s</div></div>\n",
				html.EscapeString(label), badge, pct, r.Prompt, r.Output, fmtMS(int64(r.WallMS)))
			for _, tc := range r.Tools {
				if tc.PermWaitMS != nil && *tc.PermWaitMS > 0 {
					ppct := min(100.0, float64(*tc.PermWaitMS)*100.0/float64(scale))
					fmt.Fprintf(&b, "<div class=\"row indent\"><div>perm %s</div><div class=\"bar-wrap\"><div class=\"bar perm\" style=\"width:%.1f%%\"></div></div><div class=\"right\">%s</div></div>\n",
						html.EscapeString(tc.Name), ppct, fmtMS(*tc.PermWaitMS))
				}
				var runMS int64
				if tc.RunMS != nil {
					runMS = *tc.RunMS
				}
				tpct := min(100.0, float64(runMS)*100.0/float64(scale))
				fmt.Fprintf(&b, "<div class=\"row indent\"><div>tool %s (%s)</div><div class=\"bar-wrap\"><div class=\"bar tool\" style=\"width:%.1f%%\"></div></div><div class=\"right\">%s</div></div>\n",
					html.EscapeString(tc.Name), html.EscapeString(tc.Outcome), tpct, fmtMS(runMS))
			}
		}
		b.WriteString("</div>\n")
	}
	b.WriteString("</body>\n</html>\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func writeCard(b *strings.Builder, k, v string) {
	fmt.Fprintf(b, "<div class=\"card\"><span class=\"k\">%s</span><span class=\"v\">%s</span></div>\n",
		html.EscapeString(k), html.EscapeString(v))
}
