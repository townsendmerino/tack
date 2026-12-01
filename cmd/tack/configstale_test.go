package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/proto"
)

// TestConfigStale: the daemon's check says nothing while the file is what it loaded, and names the file and the restart
// once it changed or cannot be read.
func TestConfigStale(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte("[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	check := configStale(p, cfg.Digest)
	if why := check(); why != "" {
		t.Fatalf("unchanged: %q", why)
	}
	if err := os.WriteFile(p, []byte("[servers.a]\nkind = \"goinfer-remote\"\nurl = \"v\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if why := check(); !strings.Contains(why, p) || !strings.Contains(why, "tack daemon stop") {
		t.Errorf("changed: %q", why)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if why := check(); !strings.Contains(why, "tack daemon stop") {
		t.Errorf("removed: %q", why)
	}
}

// TestTackRunHasNoConfigCheck: tack run, which the eval and pilot runners drive, builds its core with no config check,
// so nothing it does changes with this; only the daemon sets one.
func TestTackRunHasNoConfigCheck(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte("[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if coreOptions(cfg, "a", t.TempDir(), nil, nil, io.Discard).ConfigStale != nil {
		t.Error("coreOptions set a config check")
	}
}

// TestDoctorSaysTheDaemonRunsAnOlderConfig: the doctor's daemon line fails, naming the restart, when the daemon runs
// with an older config.
func TestDoctorSaysTheDaemonRunsAnOlderConfig(t *testing.T) {
	st := proto.DaemonStatusResult{Version: "v", Protocol: 1, PID: 7, Sessions: 2}
	if line, err := daemonStatusLine(st); err != nil || !strings.Contains(line, "pid 7") {
		t.Fatalf("%q, %v", line, err)
	}
	st.ConfigStale = true
	if _, err := daemonStatusLine(st); err == nil || !strings.Contains(err.Error(), "running with an older config") ||
		!strings.Contains(err.Error(), "tack daemon stop") {
		t.Errorf("stale: %v", err)
	}
	st.Halted = true
	if _, err := daemonStatusLine(st); err == nil || !strings.Contains(err.Error(), "halted true") || !strings.Contains(err.Error(), "older config") {
		t.Errorf("halted and stale: %v", err)
	}
}

// TestConfigStaleWithNoFileLoaded: a daemon that loaded no file (digest "") is current while there is still none, and
// stale once one appears; one that loaded a file is stale once it is gone.
func TestConfigStaleWithNoFileLoaded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	check := configStale(p, "")
	if why := check(); why != "" {
		t.Fatalf("no file, still none: %q", why)
	}
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if why := check(); !strings.Contains(why, "appeared") || !strings.Contains(why, "tack daemon stop") {
		t.Errorf("a file appeared: %q", why)
	}
	d, _ := config.FileDigest(p)
	gone := configStale(p, d)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if why := gone(); !strings.Contains(why, "tack daemon stop") {
		t.Errorf("the file disappeared: %q", why)
	}
}
