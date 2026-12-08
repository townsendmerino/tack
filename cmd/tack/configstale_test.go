package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// TestDoctorSaysWhichProfileTheDaemonApplied: the doctor's daemon line names the profile the daemon applied, and with no
// daemon running, the one a daemon started now would apply.
func TestDoctorSaysWhichProfileTheDaemonApplied(t *testing.T) {
	st := proto.DaemonStatusResult{Version: "v", Protocol: 1, PID: 7, Sessions: 2, Profile: "interactive-v1"}
	if line, err := daemonStatusLine(st); err != nil || !strings.Contains(line, "profile interactive-v1") {
		t.Errorf("%q, %v", line, err)
	}
	if line := notRunningLine("bundle-v1"); !strings.Contains(line, "not running") || !strings.Contains(line, "profile bundle-v1") {
		t.Errorf("not running: %q", line)
	}
}

// TestTackRunSetsNoProfileReport: tack run's core reports no profile; only the daemon sets one, so tack run's options,
// which eval and pilot runs use, are unchanged.
func TestTackRunSetsNoProfileReport(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte("[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nprofile = \"interactive-v1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := coreOptions(cfg, "a", t.TempDir(), nil, nil, io.Discard).Profile; got != "" {
		t.Errorf("coreOptions reported profile %q", got)
	}
}

// TestNotRunningLineWithNoProfile: with no profile to name, the not-running line names none.
func TestNotRunningLineWithNoProfile(t *testing.T) {
	if line := notRunningLine(""); strings.Contains(line, "profile") || !strings.Contains(line, "not running") {
		t.Errorf("%q", line)
	}
}

// TestTheDaemonReportsItsProfileAndChecksItsConfig: the daemon's core options name the profile its config applied and
// carry the config check, which tack run's do not.
func TestTheDaemonReportsItsProfileAndChecksItsConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte("[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nprofile = \"interactive-v1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	opts := daemonCoreOptions(cfg, p, t.TempDir(), nil, io.Discard)
	if opts.Profile != "interactive-v1" || opts.ConfigStale == nil || opts.ConfigStale() != "" {
		t.Errorf("profile %q, check %v", opts.Profile, opts.ConfigStale != nil)
	}
}

// TestDoctorNamesTheConfigsProfileWithNoDaemon: the doctor's daemon check, with no daemon running, names the profile this
// config applies.
func TestDoctorNamesTheConfigsProfileWithNoDaemon(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte("[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nprofile = \"interactive-v1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	state, err := os.MkdirTemp("/tmp", "tk") // short: the daemon's socket path must fit 103 bytes, which t.TempDir on macOS does not
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })
	for _, c := range doctorChecks(cfg, t.TempDir(), state, t.TempDir(), false, time.Second) {
		if c.name != "daemon" {
			continue
		}
		if line, err := c.run(context.Background()); err != nil || !strings.Contains(line, "profile interactive-v1") {
			t.Errorf("%q, %v", line, err)
		}
		return
	}
	t.Fatal("no daemon check")
}

// TestDoctorSaysTheSocketPathIsTooLong: a state directory whose socket path is over the Unix limit is named as such by the
// doctor's daemon line, not reported as connect's bare "invalid argument".
func TestDoctorSaysTheSocketPathIsTooLong(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("d", 120))
	if _, err := doctorDaemon(long, "bundle-v1"); err == nil || !strings.Contains(err.Error(), "can be at most 103") {
		t.Errorf("%v", err)
	}
}

// TestTheDaemonDefaultsToTheSessionProfile: a config that names no profile gives the daemon's sessions
// config.SessionProfile, and tack run in its own process config.DefaultProfile.
func TestTheDaemonDefaultsToTheSessionProfile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte("[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, _, err := daemonConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if opts := daemonCoreOptions(cfg, p, t.TempDir(), nil, io.Discard); opts.Profile != config.SessionProfile || !opts.Summarize {
		t.Errorf("daemon: profile %q, summarize %v", opts.Profile, opts.Summarize)
	}
	task, _, _, err := taskConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := task.Run.AppliedProfile(); got != config.DefaultProfile || task.Run.Summarize {
		t.Errorf("tack run: profile %q, summarize %v", got, task.Run.Summarize)
	}
}
