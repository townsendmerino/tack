package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, body string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestLoadDefaults(t *testing.T) {
	c, err := load(t, `
main = "mac"
[servers.mac]
kind = "goinfer-child"
binary = "/opt/goinfer-serve"
model_path = "/m/qwen2.5-7b-instruct-q4_k_m.gguf"
ctx = 16384
args = ["-backend", "metal"]
[servers.nobara]
kind = "goinfer-remote"
url = "http://nobara:8080"
model = "qwen2.5-7b-instruct-q4_k_m"
`)
	if err != nil {
		t.Fatal(err)
	}
	mac := c.Servers["mac"]
	if mac.Model != "qwen2.5-7b-instruct-q4_k_m" || mac.IdleUnload.Duration != 10*time.Minute || mac.IdleExit.Duration != 30*time.Minute {
		t.Fatalf("child defaults: %+v", mac)
	}
	if c.Run.MaxRequests != 40 || c.Run.MaxToolCalls != 100 || c.Run.MaxTokens != 2048 || c.Run.MaxWall.Duration != 30*time.Minute {
		t.Fatalf("run defaults: %+v", c.Run)
	}
	if c.Run.TurnTokens != 200_000 || c.Run.MaxErrors != 8 || c.Run.SessionTokens != 2_000_000 || c.Run.SessionToolCalls != 1000 {
		t.Fatalf("budget defaults: %+v", c.Run)
	}
	if c.Run.Subagents || c.Run.SubagentRequests != 20 || c.Run.SubagentToolCalls != 50 || c.Run.SubagentTokens != 100_000 ||
		c.Run.SubagentErrors != 4 || c.Run.SubagentWall.Duration != 10*time.Minute {
		t.Fatalf("subagent defaults: off, half the per-turn budget: %+v", c.Run)
	}
	if c.Run.SummaryRetrieve || c.Run.SummaryRetrieveShare != DefaultSummaryRetrieveShare {
		t.Fatalf("re-retrieval defaults: off, at %d%%: %v, %d", DefaultSummaryRetrieveShare, c.Run.SummaryRetrieve, c.Run.SummaryRetrieveShare)
	}
}

func TestLoadFailsLoudly(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"typo":                             {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nurll = \"y\"\n", "unknown keys: servers.a.urll"},
		"unknown kind":                     {"[servers.a]\nkind = \"ollama\"\n", "kind"},
		"child no ctx":                     {"[servers.a]\nkind = \"goinfer-child\"\nbinary = \"b\"\nmodel_path = \"m\"\n", "ctx"},
		"remote no url":                    {"[servers.a]\nkind = \"goinfer-remote\"\n", "url"},
		"mixed":                            {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\nmodel_path = \"/m\"\n", "for goinfer-child"},
		"main missing":                     {"main = \"z\"\n[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n", "names no server"},
		"no servers":                       {"main = \"z\"\n", "no [servers"},
		"bad duration":                     {"[servers.a]\nkind = \"goinfer-child\"\nbinary = \"b\"\nmodel_path = \"m\"\nctx = 1\nidle_unload = \"soon\"\n", "duration"},
		"negative temperature":             {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\ntemperature = -0.1\n", "temperature must be"},
		"top_p over 1":                     {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\ntop_p = 1.5\n", "top_p in (0, 1]"},
		"top_k zero":                       {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\ntop_k = 0\n", "top_k at least 1"},
		"negative budget":                  {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nmax_errors = -1\n", "negative"},
		"best_of over the cap":             {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nbest_of = 6\n", "best_of is 6"},
		"best_of negative":                 {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nbest_of = -1\n", "best_of is -1"},
		"fit_reply_tokens negative":        {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nfit_reply_tokens = -1\n", "fit_reply_tokens is -1"},
		"code_mode_hint without code_mode": {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\ncode_mode_hint = true\n", "code_mode_hint needs code_mode"},
		"a share over 50":                  {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nsummary_retrieve_share = 60\n", "summary_retrieve_share is 60"},
		"a negative subagent budget":       {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nsubagent_requests = -1\n", "a budget is negative"},
		"statements without summarize":     {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nsummary_statements = true\n", "summary_statements needs summarize"},
		"retrieve without summarize":       {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[run]\nsummary_retrieve = true\n", "summary_retrieve needs summarize"},
		"sandbox read relative":            {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[sandbox]\nread = [\"models\"]\n", "sandbox.read[0]"},
		"sandbox read root":                {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[sandbox]\nread = [\"/\"]\n", "not ~ or a directory holding it"},
		"sandbox read home":                {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n[sandbox]\nread = [\"~/\"]\n", "not ~ or a directory holding it"},
	}
	for name, tc := range cases {
		if _, err := load(t, tc.body); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error containing %q", name, err, tc.want)
		}
	}
}

func TestReadTokenRefusesAReadableFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tok")
	os.WriteFile(p, []byte("secret\n"), 0o644)
	if _, err := ReadToken(p); err == nil {
		t.Fatal("a 0644 token file was read")
	}
	os.Chmod(p, 0o600)
	if tok, err := ReadToken(p); err != nil || tok != "secret" {
		t.Fatalf("ReadToken = %q, %v", tok, err)
	}
}

func TestKenSection(t *testing.T) {
	base := "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"
	c, err := load(t, base)
	if err != nil || c.Ken != nil {
		t.Fatalf("no [ken]: %+v, %v", c.Ken, err)
	}
	c, err = load(t, base+"[ken]\nmodel_dir = \"/m/ken\"\n")
	if err != nil || c.Ken.Mode != "hybrid" || c.Ken.ModelDir != "/m/ken" || c.Ken.DenseRetriever != "flat-i8" {
		t.Fatalf("[ken]: %+v, %v", c.Ken, err)
	}
	for _, dr := range []string{"flat", "flat-i8", "flat-binary-i8"} {
		c, err = load(t, base+"[ken]\nmodel_dir = \"/m/ken\"\ndense_retriever = \""+dr+"\"\n")
		if err != nil || c.Ken.DenseRetriever != dr {
			t.Fatalf("dense_retriever %q: %+v, %v", dr, c.Ken, err)
		}
	}
	if c, err = load(t, base+"[ken]\nmode = \"bm25\"\n"); err != nil || c.Ken.ModelDir != "" || c.Ken.DenseRetriever != "" {
		t.Fatalf("bm25 needs no model or dense store: %+v, %v", c.Ken, err)
	}
	for body, want := range map[string]string{
		"[ken]\n":                   "model_dir is required",
		"[ken]\nmode = \"fuzzy\"\n": "ken.mode",
		"[ken]\nmodel_dir = \"/m/ken\"\ndense_retriever = \"hnsw\"\n": "ken.dense_retriever",
		"[ken]\nmode = \"bm25\"\ndense_retriever = \"hnsw\"\n":        "ken.dense_retriever",
	} {
		if _, err := load(t, base+body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", body, err, want)
		}
	}
}

func TestServerSampling(t *testing.T) {
	c, err := load(t, "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\ntemperature = 0.7\ntop_p = 0.8\ntop_k = 20\n")
	if err != nil {
		t.Fatal(err)
	}
	s := c.Servers["a"]
	if s.Temperature == nil || *s.Temperature != 0.7 || s.TopP == nil || *s.TopP != 0.8 || s.TopK == nil || *s.TopK != 20 {
		t.Fatalf("sampling %+v", s)
	}
	if c, _ := load(t, "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"); c.Servers["a"].TopK != nil {
		t.Fatal("unset top_k is not nil")
	}
}

// [sandbox] read takes ~/ paths, expanded; with no [sandbox], nothing is added.
func TestSandboxRead(t *testing.T) {
	base := "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"
	home, _ := os.UserHomeDir()
	c, err := load(t, base+"[sandbox]\nread = [\"~/models\", \"/opt/data/\"]\n")
	if err != nil || len(c.Sandbox.Read) != 2 || c.Sandbox.Read[0] != filepath.Join(home, "models") || c.Sandbox.Read[1] != "/opt/data" {
		t.Fatalf("read %q, %v", c.Sandbox.Read, err)
	}
	if c, err := load(t, base); err != nil || c.Sandbox.Read != nil {
		t.Fatalf("no [sandbox]: %q, %v", c.Sandbox.Read, err)
	}
	// A directory holding the home directory is refused; a symlink is stored as its target.
	if _, err := load(t, base+"[sandbox]\nread = ["+strconv.Quote(filepath.Dir(home))+"]\n"); err == nil || !strings.Contains(err.Error(), "holding it") {
		t.Errorf("%s, which holds ~, was accepted: %v", filepath.Dir(home), err)
	}
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "models")
	os.Symlink(target, link)
	real, _ := filepath.EvalSymlinks(target)
	if c, err := load(t, base+"[sandbox]\nread = ["+strconv.Quote(link)+"]\n"); err != nil || c.Sandbox.Read[0] != real {
		t.Errorf("a symlink: %q, %v; want its target %s", c.Sandbox.Read, err, real)
	}
}

// lean_results is a [run] setting, off by default.
func TestLeanResultsSetting(t *testing.T) {
	base := "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"
	if c, err := load(t, base); err != nil || c.Run.LeanResults {
		t.Fatalf("default: %v, %v", c.Run.LeanResults, err)
	}
	if c, err := load(t, base+"[run]\nlean_results = true\n"); err != nil || !c.Run.LeanResults {
		t.Fatalf("on: %v, %v", c.Run.LeanResults, err)
	}
}

// compact_at_cliff is a [run] setting, off by default.
func TestCompactAtCliffSetting(t *testing.T) {
	base := "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"
	if c, err := load(t, base); err != nil || c.Run.CompactAtCliff {
		t.Fatalf("default: %v, %v", c.Run.CompactAtCliff, err)
	}
	if c, err := load(t, base+"[run]\ncompact_at_cliff = true\n"); err != nil || !c.Run.CompactAtCliff {
		t.Fatalf("on: %v, %v", c.Run.CompactAtCliff, err)
	}
}

// widen_repeats is a [run] setting, off by default, apart from compact_at_cliff.
func TestWidenRepeatsSetting(t *testing.T) {
	base := "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"
	if c, err := load(t, base+"[run]\ncompact_at_cliff = true\n"); err != nil || c.Run.WidenRepeats {
		t.Fatalf("compact_at_cliff alone: widen_repeats %v, %v", c.Run.WidenRepeats, err)
	}
	if c, err := load(t, base+"[run]\nwiden_repeats = true\n"); err != nil || !c.Run.WidenRepeats || c.Run.CompactAtCliff {
		t.Fatalf("widen_repeats alone: %+v, %v", c.Run, err)
	}
}

func TestSnapshotSettings(t *testing.T) {
	load := func(run string) (*Config, error) {
		p := filepath.Join(t.TempDir(), "config.toml")
		os.WriteFile(p, []byte("main = \"a\"\n[servers.a]\nkind = \"goinfer-child\"\nbinary = \"/g\"\nmodel_path = \"/m/x.gguf\"\nctx = 16384\n[run]\n"+run), 0o600)
		return Load(p)
	}
	c, err := load("")
	if err != nil {
		t.Fatal(err)
	}
	if !*c.Run.Snapshots || c.Run.SnapshotMaxBytes != 512<<20 {
		t.Errorf("defaults: %v %d", *c.Run.Snapshots, c.Run.SnapshotMaxBytes)
	}
	if c, err = load("snapshots = false\nsnapshot_max_bytes = 7\n"); err != nil {
		t.Fatal(err)
	}
	if *c.Run.Snapshots || c.Run.SnapshotMaxBytes != 7 {
		t.Errorf("set: %v %d", *c.Run.Snapshots, c.Run.SnapshotMaxBytes)
	}
	if _, err = load("snapshot_max_bytes = -1\n"); err == nil || !strings.Contains(err.Error(), "negative") {
		t.Errorf("negative: %v", err)
	}
}

// TestDaemonSettings: [daemon] shutdown_grace defaults to 10s and index_idle to 15m when absent; both are read as
// durations, may be 0s (an explicit zero is kept, not taken for absent), and may not be negative.
func TestDaemonSettings(t *testing.T) {
	const server = "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\n"
	c, err := load(t, server)
	if err != nil || c.Daemon.ShutdownGrace.Duration != 10*time.Second || c.Daemon.IndexIdle.Duration != 15*time.Minute {
		t.Fatalf("default: %+v, %v; want 10s grace and 15m index_idle", c, err)
	}
	if c, err = load(t, server+"[daemon]\nshutdown_grace = \"3s\"\nindex_idle = \"2m\"\n"); err != nil ||
		c.Daemon.ShutdownGrace.Duration != 3*time.Second || c.Daemon.IndexIdle.Duration != 2*time.Minute {
		t.Fatalf("set: %+v, %v; want 3s and 2m", c, err)
	}
	if c, err = load(t, server+"[daemon]\nshutdown_grace = \"0s\"\nindex_idle = \"0s\"\n"); err != nil ||
		c.Daemon.ShutdownGrace.Duration != 0 || c.Daemon.IndexIdle.Duration != 0 {
		t.Fatalf("0s: %+v, %v; want 0, as written", c.Daemon, err)
	}
	if _, err = load(t, server+"[daemon]\nshutdown_grace = \"-1s\"\n"); err == nil || !strings.Contains(err.Error(), "shutdown_grace") {
		t.Fatalf("negative shutdown_grace: %v, want refused", err)
	}
	if _, err = load(t, server+"[daemon]\nindex_idle = \"-1s\"\n"); err == nil || !strings.Contains(err.Error(), "index_idle") {
		t.Fatalf("negative index_idle: %v, want refused", err)
	}
}

// TestServeSettings: [serve] names a goinfer-child to run on demand, needs a key file, unloads after 15m idle by
// default, and checks goinfer's timing lock at ~/.goinfer-timing.lock unless told otherwise.
func TestServeSettings(t *testing.T) {
	const child = "[servers.local]\nkind = \"goinfer-child\"\nbinary = \"/b\"\nmodel_path = \"/m.gguf\"\nctx = 16384\n"
	c, err := load(t, child+"[serve]\nserver = \"local\"\nkey_file = \"~/k\"\nlisten = \"100.64.0.1:8091\"\n")
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	s := c.Serve
	if s == nil || s.IdleUnload.Duration != 15*time.Minute || s.KeyFile != filepath.Join(home, "k") || s.TimingLock != filepath.Join(home, ".goinfer-timing.lock") {
		t.Fatalf("serve = %+v; want the defaults", s)
	}
	for name, c := range map[string]struct{ body, want string }{
		"no server":     {child + "[serve]\nkey_file = \"/k\"\n", "serve.server"},
		"not a child":   {child + "[servers.r]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\n[serve]\nserver = \"r\"\nkey_file = \"/k\"\n", "goinfer-child"},
		"no key":        {child + "[serve]\nserver = \"local\"\n", "key_file"},
		"negative idle": {child + "[serve]\nserver = \"local\"\nkey_file = \"/k\"\nidle_unload = \"-1m\"\n", "idle_unload"},
	} {
		if _, err := load(t, "main = \"local\"\n"+c.body); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error naming %s", name, err, c.want)
		}
	}
}

// TestOnDemandRemote: a goinfer-remote may be on demand (tack serve), with a start command for when socket activation
// is not set up; a start without on_demand, or on a child, is refused.
func TestOnDemandRemote(t *testing.T) {
	const remote = "[servers.nobara]\nkind = \"goinfer-remote\"\nurl = \"http://nobara:8091\"\n"
	c, err := load(t, remote+"on_demand = true\nstart = [\"ssh\", \"nobara\", \"tack\", \"serve\", \"-detach\"]\n")
	if err != nil || !c.Servers["nobara"].OnDemand || len(c.Servers["nobara"].Start) != 5 {
		t.Fatalf("%+v, %v", c, err)
	}
	if _, err := load(t, remote+"start = [\"ssh\"]\n"); err == nil || !strings.Contains(err.Error(), "on_demand") {
		t.Fatalf("start without on_demand: %v", err)
	}
	if _, err := load(t, "[servers.mac]\nkind = \"goinfer-child\"\nbinary = \"/b\"\nmodel_path = \"/m.gguf\"\nctx = 1\non_demand = true\n"); err == nil {
		t.Fatal("on_demand on a goinfer-child was taken")
	}
}

// TestStateDirWithDotDotIsRefused: state_dir may not hold "..", which the daemon and the sandbox would resolve
// differently after a symlink.
func TestStateDirWithDotDotIsRefused(t *testing.T) {
	_, err := load(t, "state_dir = \"/tmp/a/../b\"\n[servers.a]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\n")
	if err == nil || !strings.Contains(err.Error(), "state_dir") {
		t.Fatalf("state_dir with ..: %v, want refused", err)
	}
}

// TestStateDirWithDotDotUnderHomeIsRefused: the ".." check sees state_dir as written, before ~/ is expanded (which
// cleans the path as text and would drop the "..").
func TestStateDirWithDotDotUnderHomeIsRefused(t *testing.T) {
	_, err := load(t, "state_dir = \"~/a/../b\"\n[servers.a]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\n")
	if err == nil || !strings.Contains(err.Error(), "state_dir") {
		t.Fatalf("state_dir ~/a/../b: %v, want refused", err)
	}
}

// TestChildFallback: a goinfer-child may name a fallback, another machine's server that its sessions move to under
// memory pressure (DESIGN §8.1); it must name a server that exists, is not itself, and is not another child.
func TestChildFallback(t *testing.T) {
	const servers = "main = \"mac\"\n[servers.mac]\nkind = \"goinfer-child\"\nbinary = \"/b\"\nmodel_path = \"/m.gguf\"\nctx = 1\n%s\n" +
		"[servers.nobara]\nkind = \"goinfer-remote\"\nurl = \"http://nobara:8091\"\n" +
		"[servers.mac2]\nkind = \"goinfer-child\"\nbinary = \"/b\"\nmodel_path = \"/m.gguf\"\nctx = 1\n"
	c, err := load(t, fmt.Sprintf(servers, `fallback = "nobara"`))
	if err != nil || c.Servers["mac"].Fallback != "nobara" {
		t.Fatalf("%+v, %v", c, err)
	}
	for _, f := range []string{`fallback = "nowhere"`, `fallback = "mac"`, `fallback = "mac2"`} {
		if _, err := load(t, fmt.Sprintf(servers, f)); err == nil || !strings.Contains(err.Error(), "fallback") {
			t.Errorf("%s: %v, want refused", f, err)
		}
	}
}

// TestAllowDevel: allow_devel is a goinfer-child's, and refused on a remote, whose binary tack does not run.
func TestAllowDevel(t *testing.T) {
	c, err := load(t, "[servers.mac]\nkind = \"goinfer-child\"\nbinary = \"/b\"\nmodel_path = \"/m.gguf\"\nctx = 1\nallow_devel = true\n")
	if err != nil || !c.Servers["mac"].AllowDevel {
		t.Fatalf("%+v, %v", c, err)
	}
	if _, err := load(t, "[servers.r]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nallow_devel = true\n"); err == nil || !strings.Contains(err.Error(), "allow_devel") {
		t.Fatalf("allow_devel on a remote: %v, want refused", err)
	}
}

// TestFindRelatedIsOffUnlessAsked: [run] find_related adds a tool, which changes the fixed prompt, so it is off unless
// the config says so.
func TestFindRelatedIsOffUnlessAsked(t *testing.T) {
	const remote = "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"
	c, err := load(t, remote)
	if err != nil || c.Run.FindRelated {
		t.Fatalf("without the setting: %v, find_related %v; want off", err, c != nil && c.Run.FindRelated)
	}
	c, err = load(t, remote+"[run]\nfind_related = true\n")
	if err != nil || !c.Run.FindRelated {
		t.Fatalf("find_related = true: %v; want on", err)
	}
}

// TestAnOpenAIServer: an openai-remote takes a url, a token file and a model, and refuses what is for goinfer alone.
func TestAnOpenAIServer(t *testing.T) {
	c, err := load(t, "[servers.box]\nkind = \"openai-remote\"\nurl = \"http://box:8000\"\nmodel = \"qwen\"\n")
	if err != nil || c.Servers["box"].Kind != KindOpenAI || c.Servers["box"].Model != "qwen" {
		t.Fatalf("%+v, %v", c, err)
	}
	for name, body := range map[string]string{
		"no url":    "[servers.box]\nkind = \"openai-remote\"\n",
		"on demand": "[servers.box]\nkind = \"openai-remote\"\nurl = \"u\"\non_demand = true\n",
		"a binary":  "[servers.box]\nkind = \"openai-remote\"\nurl = \"u\"\nbinary = \"/x\"\n",
	} {
		if _, err := load(t, body); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// TestSessionModeIsTheOwnersDefault: [session] mode is one of the four modes and is validated at load; an unset one is empty (the
// caller's plan default), and a value that is not a mode, or a mistyped key, fails loudly.
func TestSessionModeIsTheOwnersDefault(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	c, err := load(t, server)
	if err != nil || c.Session.Mode != "" {
		t.Fatalf("unset: %q, %v", c.Session.Mode, err)
	}
	for _, m := range []string{"plan", "ask", "edits", "auto"} {
		c, err := load(t, server+"[session]\nmode = \""+m+"\"\n")
		if err != nil || c.Session.Mode != m {
			t.Errorf("%s: %q, %v", m, c.Session.Mode, err)
		}
	}
	for _, bad := range []string{"[session]\nmode = \"yolo\"\n", "[session]\nmode = \"\"\n", "[session]\nmod = \"auto\"\n", "[session]\nmax_mode = \"ask\"\n"} {
		if _, err := load(t, server+bad); err == nil {
			t.Errorf("%q loaded", bad)
		}
	}
}

// TestTheTripwireThresholdIsTheOwnersAndDefaultsToThree: [guard] tripwire_threshold in the owner's file; unset is 3; out of range or a typo
// fails at load.
func TestTheTripwireThresholdIsTheOwnersAndDefaultsToThree(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	c, err := load(t, server)
	if err != nil || c.Guard.TripwireThreshold != 3 {
		t.Fatalf("unset: %d, %v", c.Guard.TripwireThreshold, err)
	}
	if c, err := load(t, server+"[guard]\ntripwire_threshold = 5\n"); err != nil || c.Guard.TripwireThreshold != 5 {
		t.Errorf("5: %v, %v", c, err)
	}
	for _, bad := range []string{"[guard]\ntripwire_threshold = 0\n", "[guard]\ntripwire_threshold = -1\n", "[guard]\ntripwire_threshold = 101\n", "[guard]\ntripwire_threshold = \"3\"\n", "[guard]\ntripwire_treshold = 3\n"} {
		if _, err := load(t, server+bad); err == nil {
			t.Errorf("%q loaded", bad)
		}
	}
}

// TestPreflightSetting: [run] preflight is off unless set.
func TestPreflightSetting(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	if c, err := load(t, server); err != nil || c.Run.Preflight {
		t.Fatalf("unset: %v, %v", c.Run.Preflight, err)
	}
	if c, err := load(t, server+"[run]\npreflight = true\n"); err != nil || !c.Run.Preflight {
		t.Fatalf("set: %v, %v", c, err)
	}
}

// TestProfiles: a config with no profile gets bundle-v1, the bundle's seven settings exactly; "none" turns none of them
// on; a setting the file gives overrides its profile either way; an unknown profile fails at load.
func TestProfiles(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	bundle := []string{"edit_tolerances", "fit_window", "instructions_head", "refuse_duplicate_edits", "result_notes",
		"stop_repeats", "verify_done"}
	cases := []struct {
		name, run, profile string
		on                 []string
	}{
		{"unset", "", "bundle-v1", bundle},
		{"named", "[run]\nprofile = \"bundle-v1\"\n", "bundle-v1", bundle},
		{"none", "[run]\nprofile = \"none\"\n", "none", nil},
		{"none plus one", "[run]\nprofile = \"none\"\nverify_done = true\n", "none", []string{"verify_done"}},
		{"bundle less one", "[run]\nverify_done = false\n", "bundle-v1",
			slices.DeleteFunc(slices.Clone(bundle), func(s string) bool { return s == "verify_done" })},
		{"bundle plus a switch", "[run]\nmask_observations = true\n", "bundle-v1", append(slices.Clone(bundle), "mask_observations")},
		{"interactive", "[run]\nprofile = \"interactive-v1\"\n", "interactive-v1", append(slices.Clone(bundle), "lean_results", "mask_observations", "summarize", "history", "summary_in_context")},
		{"interactive less summarize", "[run]\nprofile = \"interactive-v1\"\nsummarize = false\n", "interactive-v1", append(slices.Clone(bundle), "lean_results", "mask_observations", "history", "summary_in_context")},
	}
	for _, tc := range cases {
		c, err := load(t, server+tc.run)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if c.Run.AppliedProfile() != tc.profile {
			t.Errorf("%s: profile %q, want %q", tc.name, c.Run.AppliedProfile(), tc.profile)
		}
		if got, want := c.Run.On(), slices.Sorted(slices.Values(tc.on)); !slices.Equal(got, want) {
			t.Errorf("%s: on %v, want %v", tc.name, got, want)
		}
		if !*c.Run.Snapshots {
			t.Errorf("%s: snapshots off; it is its own setting, on by default", tc.name)
		}
	}
	// Load leaves Profile as the file wrote it, and says which settings came from the profile rather than the file.
	c, err := load(t, server+"[run]\nverify_done = true\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.Profile != "" || !c.Run.FromProfile("fit_window") || c.Run.FromProfile("verify_done") || c.Run.FromProfile("mask_observations") {
		t.Errorf("unset: Profile %q, from the profile: fit_window %v, verify_done %v, mask_observations %v", c.Run.Profile,
			c.Run.FromProfile("fit_window"), c.Run.FromProfile("verify_done"), c.Run.FromProfile("mask_observations"))
	}
	if c, err := load(t, server+"[run]\nprofile = \"none\"\n"); err != nil || c.Run.FromProfile("fit_window") {
		t.Errorf("none: %v, %v", c, err)
	}
	if _, err := load(t, server+"[run]\nprofile = \"bundle-v2\"\n"); err == nil || !strings.Contains(err.Error(), "not a profile") {
		t.Errorf("unknown profile: %v", err)
	}
}

// TestEveryProfileNamesRunSettings: every setting a profile names is a boolean [run] key applyProfile can set.
func TestEveryProfileNamesRunSettings(t *testing.T) {
	var r Run
	fields := r.profileFields()
	for name, keys := range Profiles {
		for _, k := range keys {
			p, ok := fields[k]
			if !ok {
				t.Errorf("profile %s names %q, which profileFields lacks", name, k)
				continue
			}
			*p = true
			if !slices.Contains(r.On(), k) {
				t.Errorf("profile %s: %q's field is not the [run] key of that name", name, k)
			}
			*p = false
		}
	}
}

// TestVerifyCommands: [[verify]] declares a workspace's own verification commands in the owner's config; a session's
// workspace gets them when it is that directory, through a symlink too, and no other gets any. A relative workspace, a
// blank or multi-line command, an entry with none and a workspace named twice are refused.
func TestVerifyCommands(t *testing.T) {
	base := "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"
	ws := t.TempDir()
	link := filepath.Join(t.TempDir(), "ws")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	c, err := load(t, base+"[[verify]]\nworkspace = "+strconv.Quote(link)+"\ncommands = [\"make check\", \"./scripts/test.sh\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.VerifyCommands(ws); len(got) != 2 || got[0] != "make check" {
		t.Errorf("the workspace: %q", got)
	}
	if got := c.VerifyCommands(link); len(got) != 2 {
		t.Errorf("through its symlink: %q", got)
	}
	if got := c.VerifyCommands(filepath.Join(ws, "sub")); got != nil {
		t.Errorf("a directory under it: %q", got)
	}
	if got := c.VerifyCommands(t.TempDir()); got != nil {
		t.Errorf("another workspace: %q", got)
	}
	if c, err := load(t, base); err != nil || c.VerifyCommands(ws) != nil {
		t.Errorf("no [[verify]]: %v", err)
	}
	home, _ := os.UserHomeDir()
	if c, err := load(t, base+"[[verify]]\nworkspace = \"~/src/x\"\ncommands = [\"make\"]\n"); err != nil || c.Verify[0].Workspace != filepath.Join(home, "src", "x") {
		t.Errorf("~/: %+v, %v", c, err)
	}
	for name, body := range map[string]string{
		"a relative workspace": "[[verify]]\nworkspace = \"src/x\"\ncommands = [\"make\"]\n",
		"no workspace":         "[[verify]]\ncommands = [\"make\"]\n",
		"no commands":          "[[verify]]\nworkspace = \"/x\"\n",
		"a blank command":      "[[verify]]\nworkspace = \"/x\"\ncommands = [\" \"]\n",
		"two lines":            "[[verify]]\nworkspace = \"/x\"\ncommands = [\"make\\nrm -rf /\"]\n",
		"a workspace twice":    "[[verify]]\nworkspace = \"/x\"\ncommands = [\"a\"]\n[[verify]]\nworkspace = \"/x/\"\ncommands = [\"b\"]\n",
		"a typo":               "[[verify]]\nworkspace = \"/x\"\ncommand = [\"make\"]\n",
	} {
		if _, err := load(t, base+body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestRunFailuresNameTheProfile: no [run] rule fails because of the default profile: each switch alone loads under it,
// as under none. A [run] failure under a profile names the profile and what it turned on.
func TestRunFailuresNameTheProfile(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	var r Run
	v := reflect.ValueOf(&r).Elem()
	for i := range v.NumField() {
		f := v.Type().Field(i)
		if f.Type.Kind() != reflect.Bool || !f.IsExported() {
			continue
		}
		key := f.Tag.Get("toml")
		extra := ""
		if key == "summary_retrieve" || key == "summary_statements" {
			extra = "summarize = true\n" // its own rule, profile or none
		}
		if key == "code_mode_hint" {
			extra = "code_mode = true\n" // its own rule, profile or none
		}
		for _, profile := range []string{"", "profile = \"none\"\n"} {
			if _, err := load(t, server+"[run]\n"+profile+key+" = true\n"+extra); err != nil {
				t.Errorf("%s alone, %q: %v", key, profile, err)
			}
		}
	}
	_, err := load(t, server+"[run]\nsummary_retrieve = true\n")
	if err == nil || !strings.Contains(err.Error(), "needs summarize") || !strings.Contains(err.Error(), "profile bundle-v1 turned on") {
		t.Errorf("under the default profile: %v", err)
	}
	if _, err := load(t, server+"[run]\nprofile = \"none\"\nsummary_retrieve = true\n"); err == nil || strings.Contains(err.Error(), "profile") {
		t.Errorf("under none: %v", err)
	}
}

// TestVerifyBuild: [[verify]] build is the workspace's build check, apart from its commands; an entry may hold only a
// build; a blank or multi-line build is refused, and so is an entry with neither.
func TestVerifyBuild(t *testing.T) {
	base := "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"
	ws := t.TempDir()
	c, err := load(t, base+"[[verify]]\nworkspace = "+strconv.Quote(ws)+"\ncommands = [\"make test\"]\nbuild = \"make build\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.VerifyBuild(ws); got != "make build" {
		t.Errorf("build: %q", got)
	}
	if got := c.VerifyBuild(t.TempDir()); got != "" {
		t.Errorf("another workspace: %q", got)
	}
	if c, err := load(t, base+"[[verify]]\nworkspace = \"/x\"\nbuild = \"make\"\n"); err != nil || c.VerifyBuild("/x") != "make" {
		t.Errorf("a build alone: %v", err)
	}
	for name, body := range map[string]string{
		"a blank build":    "[[verify]]\nworkspace = \"/x\"\nbuild = \" \"\n",
		"a two-line build": "[[verify]]\nworkspace = \"/x\"\nbuild = \"make\\nrm -rf /\"\n",
		"neither":          "[[verify]]\nworkspace = \"/x\"\n",
	} {
		if _, err := load(t, base+body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestLoadRecordsTheFileDigest: Load records the SHA-256 of the bytes it decoded, and FileDigest reads the same for the
// file as it is now, so a changed file is told from an unchanged one.
func TestLoadRecordsTheFileDigest(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	body := "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"u\"\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if now, err := FileDigest(p); err != nil || len(c.Digest) != 64 || now != c.Digest {
		t.Fatalf("loaded %q, now %q, %v", c.Digest, now, err)
	}
	if err := os.WriteFile(p, []byte(body+"[run]\nfit_window = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if now, err := FileDigest(p); err != nil || now == c.Digest {
		t.Errorf("after a change: %q, %v", now, err)
	}
	if _, err := FileDigest(filepath.Join(t.TempDir(), "gone.toml")); err == nil {
		t.Error("a missing file has a digest")
	}
}

// TestProfileReplyRoom: interactive-v1 lets a reply run to 4096 tokens while fit_window reserves 2048, the reserve every
// other profile keeps with the default max_tokens; a value the file gives beats the profile's.
func TestProfileReplyRoom(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	cases := []struct {
		name, run          string
		maxTokens, reserve int
	}{
		{"bundle", "", 2048, 0},
		{"none", "[run]\nprofile = \"none\"\n", 2048, 0},
		{"interactive", "[run]\nprofile = \"interactive-v1\"\n", 4096, 2048},
		{"interactive, file's max_tokens", "[run]\nprofile = \"interactive-v1\"\nmax_tokens = 1024\n", 1024, 2048},
		{"interactive, file's reserve", "[run]\nprofile = \"interactive-v1\"\nfit_reply_tokens = 3000\n", 4096, 3000},
	}
	for _, tc := range cases {
		c, err := load(t, server+tc.run)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if c.Run.MaxTokens != tc.maxTokens || c.Run.FitReplyTokens != tc.reserve {
			t.Errorf("%s: max_tokens %d, fit_reply_tokens %d; want %d, %d", tc.name, c.Run.MaxTokens, c.Run.FitReplyTokens,
				tc.maxTokens, tc.reserve)
		}
	}
}

// TestEveryProfileNumberIsARunSetting: every number a profile sets belongs to a profile and is a numeric [run] key
// applyProfile can set.
func TestEveryProfileNumberIsARunSetting(t *testing.T) {
	var r Run
	fields := r.profileNumberFields()
	for name, nums := range ProfileNumbers {
		if _, ok := Profiles[name]; !ok {
			t.Errorf("ProfileNumbers names %q, which is not a profile", name)
		}
		for k := range nums {
			p, ok := fields[k]
			if !ok {
				t.Errorf("profile %s sets %q, which profileNumberFields lacks", name, k)
				continue
			}
			*p = -7
			v, tag := reflect.ValueOf(r), ""
			for i := range v.NumField() {
				if f := v.Field(i); f.Kind() == reflect.Int && f.Int() == -7 {
					tag = v.Type().Field(i).Tag.Get("toml")
				}
			}
			*p = 0
			if tag != k {
				t.Errorf("profile %s: %q's field is the [run] key %q", name, k, tag)
			}
		}
	}
}

// TestSessionDefault: a config with no profile gets bundle-v1 from Load, for a task tack runs in its own process, and
// interactive-v1 from LoadSession, for the daemon's conversations; a profile the file names wins under either.
func TestSessionDefault(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	for _, tc := range []struct {
		name, run, task, session string
	}{
		{"unset", "", "bundle-v1", "interactive-v1"},
		{"bundle named", "[run]\nprofile = \"bundle-v1\"\n", "bundle-v1", "bundle-v1"},
		{"none named", "[run]\nprofile = \"none\"\n", "none", "none"},
		{"interactive named", "[run]\nprofile = \"interactive-v1\"\n", "interactive-v1", "interactive-v1"},
	} {
		p := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(p, []byte(server+tc.run), 0o600); err != nil {
			t.Fatal(err)
		}
		task, err := Load(p)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		session, err := LoadSession(p)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if task.Run.AppliedProfile() != tc.task || session.Run.AppliedProfile() != tc.session {
			t.Errorf("%s: task %q, session %q; want %q, %q", tc.name, task.Run.AppliedProfile(), session.Run.AppliedProfile(),
				tc.task, tc.session)
		}
		if got, want := session.Run.MaxTokens, map[string]int{"interactive-v1": 4096}[tc.session]; want != 0 && got != want {
			t.Errorf("%s: session max_tokens %d, want %d", tc.name, got, want)
		}
	}
}

// TestKeepErrorLinesSetting: [run] keep_error_lines is off unless set, in no profile, and a wrong type or name fails.
func TestKeepErrorLinesSetting(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	for _, run := range []string{"", "[run]\nprofile = \"bundle-v1\"\n", "[run]\nprofile = \"interactive-v1\"\n"} {
		if c, err := load(t, server+run); err != nil || c.Run.KeepErrorLines {
			t.Fatalf("%q: %v", run, err)
		}
	}
	if c, err := load(t, server+"[run]\nkeep_error_lines = true\n"); err != nil || !c.Run.KeepErrorLines {
		t.Fatalf("set: %v", err)
	}
	for _, bad := range []string{"[run]\nkeep_error_lines = \"yes\"\n", "[run]\nkeep_error_line = true\n"} {
		if _, err := load(t, server+bad); err == nil {
			t.Errorf("%q loaded", bad)
		}
	}
}

// TestDeathNotesSetting: [run] death_notes is off unless set, in no profile, and a wrong type or name fails.
func TestDeathNotesSetting(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	for _, run := range []string{"", "[run]\nprofile = \"bundle-v1\"\n", "[run]\nprofile = \"interactive-v1\"\n"} {
		if c, err := load(t, server+run); err != nil || c.Run.DeathNotes {
			t.Fatalf("%q: %v", run, err)
		}
	}
	if c, err := load(t, server+"[run]\ndeath_notes = true\n"); err != nil || !c.Run.DeathNotes {
		t.Fatalf("set: %v", err)
	}
	for _, bad := range []string{"[run]\ndeath_notes = 1\n", "[run]\ndeath_note = true\n"} {
		if _, err := load(t, server+bad); err == nil {
			t.Errorf("%q loaded", bad)
		}
	}
}

// TestCycleAndWarningSettings: [run] stop_cycles and budget_warning are off unless set, in no profile, and a wrong type
// or name fails.
func TestCycleAndWarningSettings(t *testing.T) {
	const server = "main = \"m\"\n[servers.m]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\nmodel = \"q\"\n"
	for _, run := range []string{"", "[run]\nprofile = \"bundle-v1\"\n", "[run]\nprofile = \"interactive-v1\"\n"} {
		if c, err := load(t, server+run); err != nil || c.Run.StopCycles || c.Run.BudgetWarning {
			t.Fatalf("%q: %v", run, err)
		}
	}
	if c, err := load(t, server+"[run]\nstop_cycles = true\nbudget_warning = true\n"); err != nil || !c.Run.StopCycles || !c.Run.BudgetWarning {
		t.Fatalf("set: %v", err)
	}
	for _, bad := range []string{"[run]\nstop_cycles = 3\n", "[run]\nbudget_warning = 0.8\n", "[run]\nstop_cycle = true\n"} {
		if _, err := load(t, server+bad); err == nil {
			t.Errorf("%q loaded", bad)
		}
	}
}

// TestRemoteOptionalCtx: goinfer-remote and openai-remote accept an optional non-negative ctx fallback window, reject a
// negative ctx, and leave goinfer-child requiring ctx > 0.
func TestRemoteOptionalCtx(t *testing.T) {
	for _, kind := range []string{KindRemote, KindOpenAI} {
		c, err := load(t, fmt.Sprintf("[servers.r]\nkind = %q\nurl = \"http://127.0.0.1:11434\"\nmodel = \"qwen\"\nctx = 16384\n", kind))
		if err != nil || c.Servers["r"].Ctx != 16384 {
			t.Fatalf("%s ctx=16384: %+v, %v", kind, c, err)
		}
		c, err = load(t, fmt.Sprintf("[servers.r]\nkind = %q\nurl = \"http://127.0.0.1:11434\"\nmodel = \"qwen\"\n", kind))
		if err != nil || c.Servers["r"].Ctx != 0 {
			t.Fatalf("%s ctx omitted: %+v, %v", kind, c, err)
		}
		if _, err := load(t, fmt.Sprintf("[servers.r]\nkind = %q\nurl = \"http://127.0.0.1:11434\"\nctx = -1\n", kind)); err == nil || !strings.Contains(err.Error(), "ctx") {
			t.Errorf("%s ctx=-1: %v, want error naming ctx", kind, err)
		}
	}
	if _, err := load(t, "[servers.c]\nkind = \"goinfer-child\"\nbinary = \"/b\"\nmodel_path = \"/m.gguf\"\nctx = 0\n"); err == nil || !strings.Contains(err.Error(), "ctx") {
		t.Errorf("child ctx=0: %v, want refused", err)
	}
}

// TestRejectRelativeConfigPaths: file and directory settings in config.toml must be absolute or under ~/ (except binary,
// which may also be a bare program name on PATH without a path separator).
func TestRejectRelativeConfigPaths(t *testing.T) {
	const remote = "[servers.a]\nkind = \"goinfer-remote\"\nurl = \"http://127.0.0.1:8080\"\n"
	const child = "[servers.c]\nkind = \"goinfer-child\"\nbinary = \"/opt/goinfer-serve\"\nmodel_path = \"/m/q.gguf\"\nctx = 4096\n"

	// Bare binary name on PATH is allowed; ~/ paths are allowed.
	if c, err := load(t, "[servers.c]\nkind = \"goinfer-child\"\nbinary = \"goinfer-serve\"\nmodel_path = \"~/models/q.gguf\"\nctx = 4096\n"); err != nil || c.Servers["c"].Binary != "goinfer-serve" {
		t.Fatalf("bare binary + ~/ model_path: %+v, %v", c, err)
	}
	if _, err := load(t, "state_dir = \"~/tack-state\"\n"+remote+"[ken]\nmodel_dir = \"~/ken-model\"\n"); err != nil {
		t.Fatalf("~/ state_dir and ken.model_dir: %v", err)
	}

	bad := map[string]struct{ body, want string }{
		"relative state_dir":      {"state_dir = \"state\"\n" + remote, "state_dir"},
		"dot-slash state_dir":     {"state_dir = \"./state\"\n" + remote, "state_dir"},
		"tilde-only state_dir":    {"state_dir = \"~\"\n" + remote, "state_dir"},
		"relative model_path":     {"[servers.c]\nkind = \"goinfer-child\"\nbinary = \"/b\"\nmodel_path = \"models/q.gguf\"\nctx = 4096\n", "model_path"},
		"dot-slash binary":        {"[servers.c]\nkind = \"goinfer-child\"\nbinary = \"./goinfer-serve\"\nmodel_path = \"/m/q.gguf\"\nctx = 4096\n", "binary"},
		"subdir binary":           {"[servers.c]\nkind = \"goinfer-child\"\nbinary = \"bin/goinfer-serve\"\nmodel_path = \"/m/q.gguf\"\nctx = 4096\n", "binary"},
		"relative token_file":     {"[servers.a]\nkind = \"goinfer-remote\"\nurl = \"http://x\"\ntoken_file = \"tok\"\n", "token_file"},
		"openai relative token":   {"[servers.a]\nkind = \"openai-remote\"\nurl = \"http://x\"\ntoken_file = \"./tok\"\n", "token_file"},
		"relative serve.key_file": {child + "[serve]\nserver = \"c\"\nkey_file = \"serve.key\"\n", "serve.key_file"},
		"relative serve.timing":   {child + "[serve]\nserver = \"c\"\nkey_file = \"/k\"\ntiming_lock = \"timing.lock\"\n", "serve.timing_lock"},
		"relative ken.model_dir":  {remote + "[ken]\nmodel_dir = \"models/ken\"\n", "ken.model_dir"},
		"bm25 relative ken.model": {remote + "[ken]\nmode = \"bm25\"\nmodel_dir = \"models/ken\"\n", "ken.model_dir"},
	}
	for name, tc := range bad {
		if _, err := load(t, tc.body); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error containing %q", name, err, tc.want)
		}
	}
}

// TestRealPathNonexistentLeafUnderSymlink: [sandbox] read and [[verify]] workspace entries whose leaf directory does
// not exist yet still resolve symlinks on existing ancestor directories (such as /tmp -> /private/tmp on macOS).
func TestRealPathNonexistentLeafUnderSymlink(t *testing.T) {
	realBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	symParent := filepath.Join(t.TempDir(), "symroot")
	if err := os.Symlink(realBase, symParent); err != nil {
		t.Fatal(err)
	}
	throughSym := filepath.Join(symParent, "future", "ws")
	wantReal := filepath.Join(realBase, "future", "ws")

	body := fmt.Sprintf(`[servers.a]
kind = "goinfer-remote"
url = "http://127.0.0.1:8080"

[sandbox]
read = [%q]

[[verify]]
workspace = %q
commands = ["make test"]
build = "make build"
`, throughSym, throughSym)
	c, err := load(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sandbox.Read) != 1 || c.Sandbox.Read[0] != wantReal {
		t.Errorf("Sandbox.Read = %q, want [%q]", c.Sandbox.Read, wantReal)
	}
	if err := os.MkdirAll(wantReal, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := c.VerifyBuild(wantReal); got != "make build" {
		t.Errorf("VerifyBuild(%q) = %q, want %q", wantReal, got, "make build")
	}
	if got := c.VerifyCommands(throughSym); !slices.Equal(got, []string{"make test"}) {
		t.Errorf("VerifyCommands(%q) = %q, want [\"make test\"]", throughSym, got)
	}
}
