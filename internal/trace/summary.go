package trace

import "github.com/townsendmerino/tack/internal/proto"

// Summary aggregates a Trace's wall-time split, prefix losses, and window metrics (proposal-cross-layer-trace, T4).
type Summary struct {
	TotalMS           int64 `json:"total_ms"`
	ModelMS           int64 `json:"model_ms"`
	PrefillMS         int64 `json:"prefill_ms"`
	ToolMS            int64 `json:"tool_ms"`
	PermWaitMS        int64 `json:"perm_wait_ms"`
	OtherMS           int64 `json:"other_ms"`
	Requests          int   `json:"requests"`
	PrefixLosses      int   `json:"prefix_losses"`
	RePrefilledTokens int   `json:"re_prefilled_tokens"`
	PeakPrompt        int   `json:"peak_prompt"`
	Compactions       int   `json:"compactions"`
	WindowFullStops   int   `json:"window_full_stops"`
}

// Summarize computes aggregate timing and window statistics over tr.
func Summarize(tr Trace) Summary {
	s := Summary{TotalMS: tr.TotalMS}
	for _, t := range tr.Turns {
		if t.StopReason == proto.StopWindowFull {
			s.WindowFullStops++
		}
		s.Compactions += len(t.Compactions)
		for _, r := range t.Requests {
			s.Requests++
			s.ModelMS += int64(r.WallMS)
			if r.PrefillMS != nil {
				s.PrefillMS += int64(*r.PrefillMS)
			}
			if r.Prompt > s.PeakPrompt {
				s.PeakPrompt = r.Prompt
			}
			if r.PrefixLost {
				s.PrefixLosses++
				if r.Prefilled != nil {
					s.RePrefilledTokens += *r.Prefilled
				} else {
					s.RePrefilledTokens += r.Prompt
				}
			}
			for _, tc := range r.Tools {
				if tc.PermWaitMS != nil {
					s.PermWaitMS += *tc.PermWaitMS
				}
				if tc.RunMS != nil {
					s.ToolMS += *tc.RunMS
				}
			}
		}
	}
	accounted := s.ModelMS + s.ToolMS + s.PermWaitMS
	if s.TotalMS > accounted {
		s.OtherMS = s.TotalMS - accounted
	}
	return s
}
