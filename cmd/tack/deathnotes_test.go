package main

import (
	"io"
	"testing"

	"github.com/townsendmerino/tack/internal/config"
)

// TestDeathNotesReachesTheCore: [run] death_notes becomes the core's option, on and off.
func TestDeathNotesReachesTheCore(t *testing.T) {
	for _, on := range []bool{false, true} {
		cfg := &config.Config{}
		cfg.Run.DeathNotes, cfg.Run.Snapshots = on, new(bool)
		if got := coreOptions(cfg, "m", t.TempDir(), nil, nil, io.Discard).DeathNotes; got != on {
			t.Errorf("death_notes = %v: the core has %v", on, got)
		}
	}
}
