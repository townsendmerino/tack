package main

import (
	"io"
	"testing"

	"github.com/townsendmerino/tack/internal/config"
)

// TestKeepErrorLinesReachesTheCore: [run] keep_error_lines becomes the core's option, on and off.
func TestKeepErrorLinesReachesTheCore(t *testing.T) {
	for _, on := range []bool{false, true} {
		cfg := &config.Config{}
		cfg.Run.KeepErrorLines, cfg.Run.Snapshots = on, new(bool)
		if got := coreOptions(cfg, "m", t.TempDir(), nil, nil, io.Discard).KeepErrorLines; got != on {
			t.Errorf("keep_error_lines = %v: the core has %v", on, got)
		}
	}
}
