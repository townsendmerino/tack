package config

import "testing"

func TestInterpAndBanFailedRepeatSettings(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	for _, run := range []string{"", "[run]\nprofile = \"bundle-v1\"\n", "[run]\nprofile = \"interactive-v1\"\n"} {
		c, err := load(t, server+run)
		if err != nil {
			t.Fatalf("%q: %v", run, err)
		}
		if c.Run.Interp || c.Run.BanFailedRepeat || c.Run.SalienceMask {
			t.Fatalf("%q: Interp=%v BanFailedRepeat=%v SalienceMask=%v, want all false", run, c.Run.Interp, c.Run.BanFailedRepeat, c.Run.SalienceMask)
		}
	}
	c, err := load(t, server+"[run]\ninterp = true\nban_failed_repeat = true\nsalience_mask = true\n")
	if err != nil || !c.Run.Interp || !c.Run.BanFailedRepeat || !c.Run.SalienceMask {
		t.Fatalf("set: Interp=%v BanFailedRepeat=%v SalienceMask=%v err=%v", c.Run.Interp, c.Run.BanFailedRepeat, c.Run.SalienceMask, err)
	}
	for _, bad := range []string{
		"[run]\ninterp = \"yes\"\n",
		"[run]\nban_failed_repeat = 1\n",
		"[run]\nban_failed_repeats = true\n",
		"[run]\nsalience_mask = \"auto\"\n",
	} {
		if _, err := load(t, server+bad); err == nil {
			t.Errorf("%q loaded without error", bad)
		}
	}
}
