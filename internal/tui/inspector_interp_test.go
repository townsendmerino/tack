package tui

import (
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
)

func TestInspectorRows_interpSummary(t *testing.T) {
	reused := 800
	base := Inspection{
		Requests: 2,
		Output:   40,
		WallMS:   1200,
		Prompt:   1000,
		Reused:   &reused,
	}
	plain := strings.Join(inspectorRows(base, 16384, 8), "\n")
	if strings.Contains(plain, "tool vote") || strings.Contains(plain, "attn layers") {
		t.Fatalf("nil Interp unexpectedly rendered interp row:\n%s", plain)
	}

	withInterp := base
	withInterp.Interp = &proto.InterpSummary{
		ChosenTool: "read",
		Confidence: 0.52,
		Votes: []proto.ToolVoteEntry{
			{Tool: "read", Prob: 0.52},
			{Tool: "edit", Prob: 0.41},
			{Tool: "grep", Prob: 0.07},
		},
		AttnLayersCovered: 10,
		TotalLayers:       40,
	}
	rendered := strings.Join(inspectorRows(withInterp, 16384, 8), "\n")
	want := "tool vote read 0.52 · edit 0.41 · 10/40 attn layers"
	if !strings.Contains(rendered, want) {
		t.Fatalf("inspectorRows missing %q:\n%s", want, rendered)
	}
}
