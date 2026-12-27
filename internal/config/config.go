// Package config reads ~/.config/tack/config.toml (DESIGN §5.3). Every setting is a field here, validated when the
// file is loaded; an unknown key is an error, so a typo fails loudly instead of being ignored (CLAUDE.md: settings
// are config, not environment).
package config

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Config is the whole file.
type Config struct {
	// Main names the server in Servers that the main role (the loop) uses.
	Main    string            `toml:"main"`
	Servers map[string]Server `toml:"servers"`
	Run     Run               `toml:"run"`
	// Ken turns on ken's engine, the search and symbol tools and edit's symbol form; absent means none of them (DESIGN §12).
	Ken *Ken `toml:"ken"`
	// StateDir overrides where sessions, blobs and the supervised goinfer's files live; empty means the platform's
	// default (StateDir).
	StateDir string `toml:"state_dir"`
	// Sandbox widens what sandboxed commands may read (DESIGN §6.6).
	Sandbox Sandbox `toml:"sandbox"`
	// Daemon configures `tack daemon` (DESIGN §6.1).
	Daemon Daemon `toml:"daemon"`
	// Serve configures `tack serve`, the on-demand model server on the box with the GPU (DESIGN §8.2); absent means
	// this machine serves none.
	Serve *Serve `toml:"serve"`
	// Session is [session]: what the owner wants a session to start with.
	Session Session `toml:"session"`
	// Guard is [guard]: thresholds that only the owner sets, here and never in a repository's .tack/config.toml (DESIGN §6.6, "The tripwire").
	Guard Guard `toml:"guard"`
	// Verify is [[verify]]: each workspace's own verification commands, declared by the owner (Verify).
	Verify []Verify `toml:"verify"`
	// Digest is the SHA-256, in hex, of the file's bytes as Load decoded them: what a daemon compares the file with
	// later (FileDigest) to tell that it runs with an older config. It is not a setting.
	Digest string `toml:"-" json:"-"`
}

// Verify is one [[verify]] entry: command lines that verify a change in one workspace (make check, ./scripts/test.sh).
// A bash call running one counts as a verification for the rule that refuses done (loop.Config.VerifyCommands), beside
// the built-in ones. Only the owner's config declares them, never a file inside a workspace, which a repository
// controls. Counting a command changes no permission or sandbox decision: each call is approved as any other is.
type Verify struct {
	// Workspace is the workspace's root, absolute or under ~/; it is stored cleaned, with symlinks resolved when it exists.
	Workspace string `toml:"workspace"`
	// Commands are its verification command lines, each a single line; a refusal of done asks for the first.
	Commands []string `toml:"commands"`
	// Build is its build check, one command line that builds and runs no tests: what `tack doctor` and [run] preflight
	// run in the sandbox (tools.BuildCheck). They never run Commands, which may hold the task's own tests: a suite that
	// fails before the fix would read as the environment's failure. Empty means Go's build where there is a go.mod.
	Build string `toml:"build"`
}

// VerifyBuild is the build check the owner declared for the workspace at root ([[verify]] build), "" for none. root
// matches as VerifyCommands matches it.
func (c *Config) VerifyBuild(root string) string {
	root = realPath(root)
	for _, v := range c.Verify {
		if v.Workspace == root {
			return v.Build
		}
	}
	return ""
}

// VerifyCommands is the verification commands the owner declared for the workspace at root, nil for none. root matches
// an entry when it is the same directory, symlinks resolved; a directory under it does not.
func (c *Config) VerifyCommands(root string) []string {
	root = realPath(root)
	for _, v := range c.Verify {
		if v.Workspace == root {
			return v.Commands
		}
	}
	return nil
}

// realPath is p made absolute and clean, with symlinks resolved through its deepest existing ancestor.
func realPath(p string) string {
	p = filepath.Clean(p)
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	var rest []string
	for d := p; ; d = filepath.Dir(d) {
		if r, err := filepath.EvalSymlinks(d); err == nil {
			for _, seg := range slices.Backward(rest) {
				r = filepath.Join(r, seg)
			}
			return r
		}
		if filepath.Dir(d) == d {
			return p
		}
		rest = append(rest, filepath.Base(d))
	}
}

// Session is [session] in the owner's own config.toml. A repository's .tack/config.toml has a [session] of its own with no
// such setting: it cannot pick a mode (DESIGN §6.6).
type Session struct {
	// Mode is the mode the TUI starts a session in when -mode is not given: plan, ask, edits or auto. Unset means plan.
	Mode string `toml:"mode"`
}

// Guard is [guard] in the owner's own config.toml. A repository's .tack/config.toml has no such table: an unknown setting there is an error,
// so a repository cannot move the threshold, and no model or file can.
type Guard struct {
	// TripwireThreshold is how many shell calls with a shape that has no honest use hold a session for the owner's review (default 3, at
	// least 1, at most 100).
	TripwireThreshold int `toml:"tripwire_threshold"`
}

// DefaultTripwireThreshold is Guard.TripwireThreshold when the owner sets none.
const DefaultTripwireThreshold = 3

// Serve is [serve]: what `tack serve` runs on demand on nobara (DESIGN §8.2). It runs Server, a goinfer-child of
// [servers], behind its own listener: the first request starts it (refused while goinfer's timing lock is held), and
// after IdleUnload without a request the model unloads and the processes exit.
type Serve struct {
	Server string `toml:"server"`
	// Listen is the address to listen on when systemd does not hand tack serve its socket (started over ssh): the
	// tailnet address and a port.
	Listen string `toml:"listen"`
	// KeyFile holds the bearer key every client presents (mode 0600).
	KeyFile    string   `toml:"key_file"`
	IdleUnload Duration `toml:"idle_unload"` // default 15m
	// TimingLock is goinfer's timing lock (scripts/timing_lock.py); default ~/.goinfer-timing.lock.
	TimingLock string `toml:"timing_lock"`
}

// Daemon is [daemon].
type Daemon struct {
	// ShutdownGrace is how long a shutdown lets running tool calls finish before it cancels their turns (default 10s;
	// 0s cancels them at once).
	ShutdownGrace Duration `toml:"shutdown_grace"`
	// IndexIdle is how long a workspace's in-memory search, symbol and completion indexes stay open after its last
	// turn ends before the daemon closes them (default 15m; 0s keeps them open until shutdown). A workspace whose
	// directory is gone is closed at the end of its turn without waiting.
	IndexIdle Duration `toml:"index_idle"`
}

// Sandbox is [sandbox]. With none of it, a sandboxed command reads only the system, the toolchains and the workspace.
type Sandbox struct {
	// Read are more directories commands may read, such as ~/models for tests that load a checkpoint; each is
	// absolute or under ~/, and neither the home directory nor one holding it (/, /Users). It is stored with symlinks
	// resolved, as Seatbelt matches real paths. The secrets deny-list still applies inside.
	Read []string `toml:"read"`
}

// Server kinds.
const (
	KindChild  = "goinfer-child"  // a goinfer-serve tack starts and supervises on this machine (DESIGN §8.1)
	KindRemote = "goinfer-remote" // a goinfer-serve running elsewhere, e.g. on nobara (DESIGN §8.2)
	// KindOpenAI is a server speaking the OpenAI-compatible /v1/chat/completions (internal/server/openai; P1 step 7):
	// goinfer's own, or another. It takes url, token_file, model and optional ctx, as a goinfer-remote does, and nothing on demand.
	KindOpenAI = "openai-remote"
)

// Server is one model server.
type Server struct {
	Kind string `toml:"kind"`
	// Model is the model id to request. For a child it is also the name the model is loaded under.
	Model string `toml:"model"`

	// goinfer-child (and optional ctx fallback on goinfer-remote and openai-remote)
	Binary    string `toml:"binary"`     // path to goinfer-serve, or program name on PATH
	ModelPath string `toml:"model_path"` // the checkpoint, read from ~/models (never the archive)
	// Ctx is the context window in tokens: required on goinfer-child (goinfer's planner admits or refuses it as asked),
	// and optional on goinfer-remote and openai-remote as a fallback window when /v1/models reports none.
	Ctx        int      `toml:"ctx"`
	Args       []string `toml:"args"`        // extra goinfer-serve flags, e.g. ["-backend", "metal"]
	IdleUnload Duration `toml:"idle_unload"` // unload the model after this long without a request (default 10m)
	IdleExit   Duration `toml:"idle_exit"`   // stop the child after this long without a request (default 30m)
	// Fallback names another machine's server (nobara's) that this child's sessions move to while this machine's
	// memory pressure is warning or worse (DESIGN §8.1); empty means they wait for it to fall.
	Fallback string `toml:"fallback"`
	// AllowDevel lets this child be a goinfer-serve other than the release this tack pins (models.GoinferVersion): one built
	// from a checkout, which reports a pseudo-version (or +dirty, or (devel)) that no pin can check. Without it any other
	// version is refused.
	AllowDevel bool `toml:"allow_devel"`

	// goinfer-remote
	URL string `toml:"url"`
	// TokenFile holds the server's bearer token (mode 0600). The Keychain replaces it (DESIGN §5.3).
	TokenFile string `toml:"token_file"`
	// OnDemand says the server is tack serve (DESIGN §8.2): started when a session needs it, waited on while it loads,
	// and busy while a timed run holds the box. Start, when set, is the command that starts it when nothing answers
	// (tack serve -detach over ssh, run as these arguments, never through a local shell); without it, systemd's socket
	// activation on the box starts it at the first connection.
	OnDemand bool     `toml:"on_demand"`
	Start    []string `toml:"start"`

	// Sampling sent with every request, for either kind; unset leaves goinfer's default (or the model's own, where its
	// GGUF recommends one).
	Temperature *float64 `toml:"temperature"` // at least 0
	TopP        *float64 `toml:"top_p"`       // above 0, at most 1
	TopK        *int     `toml:"top_k"`       // at least 1
}

// Ken configures ken's engine (ken v1.11.0, engine.Options). ModelDir is always explicit: tack does not rely on ken's
// ~/.ken/model default (DESIGN §12).
type Ken struct {
	Mode           string `toml:"mode"`            // "bm25", "semantic", "hybrid" (default) or "hybrid-rerank"
	ModelDir       string `toml:"model_dir"`       // the Model2Vec directory; required for every mode but bm25
	DenseRetriever string `toml:"dense_retriever"` // "flat", "flat-i8" (default when vectors are built) or "flat-binary-i8"
}

// Run holds a turn's budgets for `tack run` (DESIGN §6.3) and the loop's settings. Every plain bool field is an
// on-or-off switch: Run.On lists the ones that are on, and the E1 arm checks compare that list, so a new plain bool here
// is a switch those checks see. A setting that is not a switch takes another type (Snapshots is a *bool).
type Run struct {
	// Profile is the profile the file names (Profiles), empty when it names none. Load applies it, or DefaultProfile
	// when it is empty (LoadSession: SessionProfile), and leaves this field as the file wrote it: the profile applied is
	// AppliedProfile. A setting the
	// file gives explicitly overrides its profile's value, so a setting below marked "In bundle-v1" is on unless the file
	// sets it to false or names another profile.
	Profile      string   `toml:"profile"`
	MaxRequests  int      `toml:"max_requests"`   // model requests per turn (default 40)
	MaxToolCalls int      `toml:"max_tool_calls"` // tool calls per turn (default 100)
	MaxWall      Duration `toml:"max_wall"`       // wall time per turn (default 30m)
	MaxTokens    int      `toml:"max_tokens"`     // output tokens per request (default 2048, 4096 in interactive-v1; it comes out of the window)
	// TurnTokens and SessionTokens count the tokens the server computes: prefilled plus output (loop.Budget).
	TurnTokens int `toml:"turn_tokens"` // per turn (default 200000)
	MaxErrors  int `toml:"max_errors"`  // tool calls in a row ending in an error or a denial (default 8)
	// Subagents gives a session the task tool: a child session, read-only, with its own context and the budget below,
	// answers a question (core.Options.Subagents; DESIGN §6.3). Its tokens count toward the parent's budgets. Default off,
	// and not an E1 arm setting until a screen registers it.
	Subagents         bool     `toml:"subagents"`
	SubagentRequests  int      `toml:"subagent_requests"`   // a child's model requests (default 20)
	SubagentToolCalls int      `toml:"subagent_tool_calls"` // a child's tool calls (default 50)
	SubagentWall      Duration `toml:"subagent_wall"`       // a child's wall time (default 10m)
	SubagentTokens    int      `toml:"subagent_tokens"`     // the tokens a child's server computes (default 100000)
	SubagentErrors    int      `toml:"subagent_errors"`     // a child's failed calls in a row (default 4)
	SessionTokens     int      `toml:"session_tokens"`      // per session (default 2000000)
	SessionToolCalls  int      `toml:"session_tool_calls"`  // per session (default 1000)
	// FitWindow caps each tool result at the room the window has left (loop.Config.FitWindow;
	// e1-calibration-preregistration-2026-10-18.md §4.6). In bundle-v1.
	FitWindow bool `toml:"fit_window"`
	// StopRepeats ends a turn when one call repeats unchanged (loop.Config.StopRepeats;
	// e1-calibration-preregistration-2026-10-18.md §4.5). In bundle-v1.
	StopRepeats bool `toml:"stop_repeats"`
	// KeepErrorLines keeps, in a tool result cut to the result cap or the window, the lines from the omitted middle that
	// look like errors (loop.Config.KeepErrorLines), within the same limit. Default off; not an E1 arm setting.
	KeepErrorLines bool `toml:"keep_error_lines"`
	// DeathNotes says in a bash result why the command died: that it printed nothing for most of its timeout, or that
	// the same command line keeps failing with no file changed (loop.Config.DeathNotes). Default off; not an E1 arm setting.
	DeathNotes bool `toml:"death_notes"`
	// StopCycles ends a turn with cycle_loop when a sequence of 2 to 4 calls has run 3 times with unchanged results
	// (loop.Config.StopCycles). Default off; not an E1 arm setting.
	StopCycles bool `toml:"stop_cycles"`
	// BudgetWarning tells the model once a turn that a per-turn budget (requests, tool calls, wall time, tokens) has passed
	// 80% (loop.Config.BudgetWarning). Default off; not an E1 arm setting.
	BudgetWarning bool `toml:"budget_warning"`
	// MaskObservations replaces superseded reads and old command output with one-line stubs once the prompt passes 75% of
	// the window, a compaction recorded as an event (loop.Config.MaskObservations; calibration §15.2). Default off.
	MaskObservations bool `toml:"mask_observations"`
	// Summarize adds compaction's summarizing step: past 75% of the window, when masking cannot bring the prompt under, the
	// oldest half of the turns before the last 3 requests become one summary message (loop.Config.Summarize; DESIGN §7.6).
	// It needs the server to list a thinking-off alias, or the summary is the user messages and anchors alone. Default
	// off, and not an E1 arm setting until a screen registers it.
	Summarize bool `toml:"summarize"`
	// SummaryStatements has the summarizer answer with the lines to add, change or end, which tack applies, so a line it
	// does not name stays (loop.Config.SummaryStatements; DESIGN §7.6, ADR-012). It needs summarize. Default off, and not
	// an E1 arm setting.
	SummaryStatements bool `toml:"summary_statements"`
	// SummaryInContext writes each summary with one request that extends the conversation, so the server reuses the prefix
	// it holds instead of reading the turns from nothing; the chunked summarizer writes it when that request would not fit
	// or fails (loop.Config.SummaryInContext). It does nothing without summarize, so a profile that has it can turn
	// summarize off, nor with summary_statements. In interactive-v1; not an E1 arm setting.
	SummaryInContext bool `toml:"summary_in_context"`
	// SummaryRetrieve re-retrieves after each summary: the summary's open threads are searched through ken, and the hits,
	// within SummaryRetrieveShare percent of the window, become its last section (loop.Config.SummaryRetrieve; DESIGN
	// §7.6, step 3). It needs summarize. Default off, and not an E1 arm setting until a screen registers it.
	SummaryRetrieve bool `toml:"summary_retrieve"`
	// SummaryRetrieveShare is re-retrieval's budget, in percent of the window: 1 to 50, default 10 (DESIGN §7.4's
	// auto-context share). It comes out of what the summary frees.
	SummaryRetrieveShare int `toml:"summary_retrieve_share"`
	// ResultNotes says what to do after an empty search or an unchanged repeat (loop.Config.ResultNotes;
	// e1-calibration-preregistration-2026-10-18.md §4.4). In bundle-v1.
	ResultNotes bool `toml:"result_notes"`
	// EditMessages makes a failed edit say where the text or the file is instead (tools.Options.EditMessages;
	// e1-calibration-preregistration-2026-10-18.md §4.1). Default off.
	EditMessages bool `toml:"edit_messages"`
	// NoInstructions loads no instruction file, even under --instructions whole (calibration §4.8: whole against none).
	NoInstructions bool `toml:"no_instructions"`
	// InstructionsHead loads only the instruction file's budgeted head: its first section and an outline of its headings,
	// capped at 15% of the window (core.Options.InstructionsHead; calibration §12.12). In bundle-v1.
	InstructionsHead bool `toml:"instructions_head"`
	// RefuseDuplicateEdits refuses an edit identical to one already applied to the same file this session
	// (tools.Options.RefuseDuplicateEdits; calibration §12.14). In bundle-v1.
	RefuseDuplicateEdits bool `toml:"refuse_duplicate_edits"`
	// VerifyDone refuses an edit task's done, up to 3 times, until a verification has run since the last change: go build,
	// vet or test; outside a Go workspace pytest, npm or pnpm test, cargo build or test, or make test; anywhere, a [[verify]]
	// command (loop.IsVerification; calibration §4.2, §12.15). In a workspace with none of those, done is refused 3 times
	// and then recorded unverified, so such a workspace should declare one in [[verify]]. In bundle-v1.
	VerifyDone bool `toml:"verify_done"`
	// BuildAfterEdit builds a .go file's package after each successful edit or write and appends its errors when it does not
	// build (loop.Config.BuildAfterEdit; a C6 candidate, not yet registered). Default off.
	BuildAfterEdit bool `toml:"build_after_edit"`
	// RestateTask makes the refusal of an edit task's done with no change quote the task back (loop.Config.RestateTask; a C6
	// candidate, not yet registered). Default off.
	RestateTask bool `toml:"restate_task"`
	// EditLines gives edit its line form, start_line and end_line in place of old_string (tools.Options.LineEdits;
	// calibration §4.9, a candidate, not yet registered). Default off.
	EditLines bool `toml:"edit_lines"`
	// CurrentSymbol gives a repeated edit whose text is not in the file a note with the current text of the symbol it aimed
	// at (core.Options.CurrentSymbol; calibration §12.20, a candidate). Without [ken], tack opens ken's index in bm25 mode
	// for the spans alone, at the first note, and adds no tool. Default off.
	CurrentSymbol bool `toml:"current_symbol"`
	// EditTolerances lets an edit of a .go file whose old_string has no exact match apply where one tolerance places it
	// uniquely, when the file still parses (tools.Options.EditTolerances; calibration §12.22). In bundle-v1.
	EditTolerances bool `toml:"edit_tolerances"`
	// LeanResults cuts a whole-file read at 80 lines and grep at 30 matches, each with its narrowing hint, so exploring
	// takes less of the window (tools.Options.LeanResults; calibration §16.1). Default off.
	LeanResults bool `toml:"lean_results"`
	// History gives sessions the history tool, which searches the session's own log for what mask_observations and
	// summarize set aside, and points their stubs and summaries at it (core.Options.History). In interactive-v1; not an
	// E1 arm setting.
	History bool `toml:"history"`
	// Knowledge reads the workspace's .agents/knowledge/ pages on demand (core.Options.Knowledge; ADR-007). Default off,
	// and no E1 arm may turn it on (pilot.RunSettings leaves it out): one run's notes must never reach another.
	Knowledge bool `toml:"knowledge"`
	// SectionSearch asks ken, before each prompt, for the instruction file's sections that match the message, and adds
	// them to it (core.Options.SectionSearch; DESIGN §2.3, ken's route). Default off: the search runs on the critical
	// path, and its registered latency rule (p95 ≤ 100 ms inline) has not been measured yet
	// (docs/measurements/searchfiles-exactness-goinfer-2026-11-08.md, the night run spec). Not an E1 arm setting.
	SectionSearch bool `toml:"section_search"`
	// RecentlyChanged gives sessions the recently_changed tool: uncommitted changes and recent commits, from git
	// (tools.Options.RecentlyChanged; DESIGN §6.5). Default off, so measured runs keep their tool set, and not an E1 arm
	// setting until one is registered.
	RecentlyChanged bool `toml:"recently_changed"`
	// FindRelated gives sessions the find_related tool: code similar in meaning to a place in the repository, from ken's
	// vectors (tools.Options.FindRelated; DESIGN §6.5). It is listed only when ken runs in semantic or hybrid mode. Default
	// off, so measured runs keep their tool set, and not an E1 arm setting until one is registered.
	FindRelated bool `toml:"find_related"`
	// CompactAtCliff makes the loop react when stuck: it compacts at fit_window's nearly-full note and when a repeat loop
	// meets it, and widens a repeated whole read or grep (loop.Config.CompactAtCliff; calibration §16.2). Default off.
	CompactAtCliff bool `toml:"compact_at_cliff"`
	// WidenRepeats shows a whole read or a grep again with a wider cap when it is asked for again unchanged (3 times, then all
	// of a file or 10 times a grep's cap; loop.Config.WidenRepeats). Default off; separate from compact_at_cliff and not yet screened.
	WidenRepeats bool `toml:"widen_repeats"`
	// CodeMode gives sessions run_script: one Starlark script calling the read-only tools (read, glob, grep, search,
	// symbol and the like) as functions, of which only what it prints returns (tools.Options.CodeMode;
	// task-harness-article-ideas-2026-11.md §1). Each call inside counts toward the turn's tool-call budget. Default off;
	// an E1 arm setting for C17 (calibration pre-registration §23).
	CodeMode bool `toml:"code_mode"`
	// CodeModeHint ends the system prompt with one line naming run_script and when to use it (loop.Config.CodeModeHint;
	// C18, calibration pre-registration §24). It needs code_mode. Default off.
	CodeModeHint bool `toml:"code_mode_hint"`
	// InjectContext puts the code ken finds for a session's first prompt, up to 1,600 tokens, into its first message
	// (core.Options.InjectContext; calibration §13.1). Without [ken], tack opens ken's index in bm25 mode for it, at the
	// first prompt, and adds no tool. Default off.
	InjectContext bool `toml:"inject_context"`
	// RepoMap puts a generated map of the repository, its most-referenced Go files and their exported symbols in at most
	// 3,000 bytes, into a session's first message after the instruction head (core.Options.RepoMap; calibration §13.3).
	// Without [ken], tack opens ken's index in bm25 mode for it, at the first prompt, and adds no tool. Default off.
	RepoMap bool `toml:"repo_map"`
	// Snapshots takes a snapshot of the working tree before each bash call, so a command's changes can be rewound and what a
	// snapshot can undo needs no question (DESIGN §6.8). On unless set to false, which E1 does. SnapshotMaxBytes is the largest
	// tree it covers, ignored files counted (default 512 MiB); a larger one gets none, and the guard keeps asking.
	Snapshots        *bool `toml:"snapshots"`
	SnapshotMaxBytes int64 `toml:"snapshot_max_bytes"`
	// BestOf makes an edit task up to this many attempts, each a fresh session, keeping the first whose change builds and
	// passes the changed packages' own tests (cmd/tack/bestof.go; calibration §15.3). 0 or 1 is one attempt, the default.
	// It needs a clean git workspace: between attempts tack restores the tree to where it started.
	BestOf int `toml:"best_of"`
	// FitReplyTokens is the reply fit_window's reserve allows for, in max_tokens' place (loop.Config.FitReplyTokens;
	// docs/measurements/e1-window-estimate-2026-11-30.md). 0, the default, is max_tokens: the reserve as it was before
	// the setting, so every registered arm is unchanged. It does not change max_tokens. interactive-v1 sets it (ProfileNumbers).
	FitReplyTokens int `toml:"fit_reply_tokens"`
	// Preflight runs the workspace's build check (go build where there is a go.mod) once in the sandbox before a session's
	// first request; when the environment fails it (the sandbox, a missing toolchain, the network) tack says so and ends that
	// turn before any request, recorded as a preflight event, so it is never charged to the model (core.Options.Preflight).
	// It changes no request's bytes. Default off; not an E1 arm setting.
	Preflight bool `toml:"preflight"`
	// Interp asks a supporting goinfer server for constrained tool-vote probabilities and attention-layer coverage on
	// /v1/messages, recording them in usage.interp (loop.Config.Interp). Default off.
	Interp bool `toml:"interp"`
	// BanFailedRepeat instructs a supporting goinfer server's constrained tool grammar to exclude any tool call that failed
	// or was refused on the previous step, plus read-only calls that already repeated with an unchanged result until a file
	// changes (loop.Config.BanFailedRepeat). Default off.
	BanFailedRepeat bool `toml:"ban_failed_repeat"`
	// SalienceMask ranks non-superseded observation-masking candidates by full-attention salience density (salience / tokens)
	// reported by a supporting goinfer server, stubbing the lowest-density half of candidate bytes first (loop.Config.SalienceMask).
	// Default off.
	SalienceMask bool `toml:"salience_mask"`
	// BanRepeatTool excludes the repeated read-only or consecutively failing tool's name at token 1 for the next request
	// via goinfer's constrained grammar while keeping the prompt unchanged, ignoring [window nearly full] results
	// (loop.Config.BanRepeatTool). Default off.
	BanRepeatTool bool `toml:"ban_repeat_tool"`

	// applied is the profile Load applied; fromProfile is the settings it turned on that the file did not set.
	applied     string
	fromProfile map[string]bool
}

// DefaultProfile is the profile a config with no [run] profile gets for a task tack runs in its own process (tack run,
// tack fix): the measured bundle of loop changes, under the E1 calibration conditions (Profiles).
const DefaultProfile = "bundle-v1"

// SessionProfile is the profile a config with no [run] profile gets for the daemon's sessions (LoadSession), where
// each turn starts from the turns before it (ADR-013).
const SessionProfile = "interactive-v1"

// Profiles are the named profiles, each the [run] settings it turns on; a setting it does not list stays as the file
// sets it.
//   - bundle-v1 is the bundle as calibration §12.25 adopted it, on the evidence of
//     docs/measurements/e1-calibration-c6-powered-2026-10-31.md. A measured profile is never edited: a changed
//     combination is a new name.
//   - none is the do-nothing arm, which the E1 runners pin (pilot.TackConfig).
//   - interactive-v1 is bundle-v1 plus lean_results, mask_observations and summarize, history, the tool that gets back
//     what those set aside, and summary_in_context, for the owner's TUI and daemon sessions (docs/design/proposal-interactive-profile-2026-12.md).
//     It is SessionProfile, the daemon's default, and in no eval arm. It is unmeasured: each of its settings was
//     screened on one-turn tasks only, so it may change until it is measured. It also sets numbers (ProfileNumbers).
var Profiles = map[string][]string{
	"none": nil,
	"bundle-v1": {"fit_window", "stop_repeats", "result_notes", "instructions_head", "refuse_duplicate_edits", "verify_done",
		"edit_tolerances"},
	"interactive-v1": {"fit_window", "stop_repeats", "result_notes", "instructions_head", "refuse_duplicate_edits", "verify_done",
		"edit_tolerances", "lean_results", "mask_observations", "summarize", "history", "summary_in_context"},
}

// ProfileNumbers are the numeric [run] settings a profile sets, by key, when the file does not set them. interactive-v1
// lets a reply run to 4096 tokens while fit_window keeps reserving 2048, the room the default max_tokens reserves, so
// longer answers cost no window on an ordinary request; a reply past the reserve takes the margin and then stops at
// the window (docs/measurements/e1-interactive-live-2026-12-07.md, "What it means").
var ProfileNumbers = map[string]map[string]int{
	"interactive-v1": {"max_tokens": 4096, "fit_reply_tokens": 2048},
}

// profileNumberFields are the numeric settings a profile may set, by their [run] key.
func (r *Run) profileNumberFields() map[string]*int {
	return map[string]*int{"max_tokens": &r.MaxTokens, "fit_reply_tokens": &r.FitReplyTokens}
}

// profileFields are the settings a profile may name, by their [run] key.
func (r *Run) profileFields() map[string]*bool {
	return map[string]*bool{
		"fit_window": &r.FitWindow, "stop_repeats": &r.StopRepeats, "result_notes": &r.ResultNotes,
		"instructions_head": &r.InstructionsHead, "refuse_duplicate_edits": &r.RefuseDuplicateEdits,
		"verify_done": &r.VerifyDone, "edit_tolerances": &r.EditTolerances,
		"lean_results": &r.LeanResults, "mask_observations": &r.MaskObservations, "summarize": &r.Summarize, "history": &r.History,
		"summary_in_context": &r.SummaryInContext,
	}
}

// On is the [run] keys of r's on-or-off settings that are on, sorted: what a profile and the file together turned on.
func (r *Run) On() []string {
	var on []string
	v := reflect.ValueOf(r).Elem()
	for i := range v.NumField() {
		if f := v.Type().Field(i); f.Type.Kind() == reflect.Bool && v.Field(i).Bool() {
			on = append(on, f.Tag.Get("toml"))
		}
	}
	slices.Sort(on)
	return on
}

// AppliedProfile is the profile Load or LoadSession applied: the file's, or their default when it names none.
func (r *Run) AppliedProfile() string { return r.applied }

// FromProfile reports whether the [run] setting key is on because the applied profile turned it on, not because the file
// set it. An explicit command-line flag beats such a setting (cmd/tack: --instructions whole over instructions_head).
func (r *Run) FromProfile(key string) bool { return r.fromProfile[key] }

// applyProfile turns on the settings of r's profile, and sets its numbers, where the file did not set them itself
// (defined reports that).
func (r *Run) applyProfile(defined func(key string) bool, def string) error {
	r.applied = cmp.Or(r.Profile, def)
	on, ok := Profiles[r.applied]
	if !ok {
		return fmt.Errorf("run.profile = %q is not a profile (%s)", r.applied, strings.Join(slices.Sorted(maps.Keys(Profiles)), ", "))
	}
	r.fromProfile = map[string]bool{}
	fields := r.profileFields()
	for _, k := range on {
		if !defined(k) {
			*fields[k] = true
			r.fromProfile[k] = true
		}
	}
	nums := r.profileNumberFields()
	for k, v := range ProfileNumbers[r.applied] {
		if !defined(k) {
			*nums[k] = v
		}
	}
	return nil
}

// MaxBestOf is the most attempts best_of may ask for.
const MaxBestOf = 5

// DefaultSummaryRetrieveShare is summary_retrieve_share's default, in percent of the window.
const DefaultSummaryRetrieveShare = 10

// Duration is a time.Duration written as a string ("10m").
type Duration struct {
	time.Duration
	set bool // the config file gave it, so a zero is meant, not absent
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	d.Duration, d.set = v, true
	return nil
}

// Set says whether the config file gave the duration: a default fills only one it did not.
func (d Duration) Set() bool { return d.set }

// Path is the config file's location: ~/.config/tack/config.toml on every platform.
func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "tack", "config.toml"), nil
}

// StateDir is the platform's directory for tack's state: ~/Library/Application Support/tack on macOS,
// ~/.local/state/tack elsewhere.
func StateDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "tack"), nil
	}
	return filepath.Join(home, ".local", "state", "tack"), nil
}

// Load reads and validates the file at path, applying defaults, for a task tack runs in its own process: a file that
// names no profile gets DefaultProfile.
func Load(path string) (*Config, error) { return loadWith(path, DefaultProfile) }

// LoadSession is Load for the daemon, whose sessions are conversations: a file that names no profile gets
// SessionProfile.
func LoadSession(path string) (*Config, error) { return loadWith(path, SessionProfile) }

func loadWith(path, defaultProfile string) (*Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	c.Digest = digest(b)
	md, err := toml.Decode(string(b), &c)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if und := md.Undecoded(); len(und) > 0 {
		var keys []string
		for _, k := range und {
			keys = append(keys, k.String())
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("config %s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	if md.IsDefined("session", "mode") && !ValidMode(c.Session.Mode) {
		return nil, fmt.Errorf("config %s: [session] mode: %q is not a mode (plan, ask, edits or auto)", path, c.Session.Mode)
	}
	if !md.IsDefined("guard", "tripwire_threshold") {
		c.Guard.TripwireThreshold = DefaultTripwireThreshold
	} else if t := c.Guard.TripwireThreshold; t < 1 || t > 100 {
		return nil, fmt.Errorf("config %s: [guard] tripwire_threshold: %d is not between 1 and 100", path, t)
	}
	if err := c.Run.applyProfile(func(k string) bool { return md.IsDefined("run", k) }, defaultProfile); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		if on := slices.Sorted(maps.Keys(c.Run.fromProfile)); strings.HasPrefix(err.Error(), "run:") && len(on) > 0 {
			// No rule today joins a profile's settings to another, but a [run] failure says what the profile turned on.
			err = fmt.Errorf("%w (profile %s turned on %s; [run] profile = \"none\" turns them off)", err, c.Run.applied, strings.Join(on, ", "))
		}
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return &c, nil
}

// ValidMode reports whether m is one of the permission modes (DESIGN §6.6). The list is repeated here because this package
// imports nothing of tack's; internal/proto's Mode is the source, and a test in cmd/tack holds them together.
func ValidMode(m string) bool {
	switch m {
	case "plan", "ask", "edits", "auto":
		return true
	}
	return false
}

func (c *Config) validate() error {
	if err := c.validateVerify(); err != nil {
		return err
	}
	for i, raw := range c.Sandbox.Read {
		p := filepath.Clean(expand(raw))
		if !filepath.IsAbs(p) {
			return fmt.Errorf("sandbox.read[%d] = %q: want an absolute directory or one under ~/, not ~ or a directory holding it", i, raw)
		}
		p = realPath(p)
		home, _ := os.UserHomeDir()
		if home != "" {
			home = realPath(home)
		}
		if rel, err := filepath.Rel(p, filepath.Clean(home)); home != "" && err == nil && !strings.HasPrefix(rel, "..") {
			return fmt.Errorf("sandbox.read[%d] = %q: want an absolute directory or one under ~/, not ~ or a directory holding it", i, raw)
		}
		c.Sandbox.Read[i] = p
	}
	if len(c.Servers) == 0 {
		return errors.New("no [servers.<name>] defined")
	}
	if c.Main == "" {
		if len(c.Servers) != 1 {
			return errors.New("main is required when more than one server is defined")
		}
		for name := range c.Servers {
			c.Main = name
		}
	}
	if _, ok := c.Servers[c.Main]; !ok {
		return fmt.Errorf("main = %q names no server", c.Main)
	}
	for name, s := range c.Servers {
		rawBinary, rawModelPath, rawTokenFile := s.Binary, s.ModelPath, s.TokenFile
		s.Binary, s.ModelPath, s.TokenFile = expand(s.Binary), expand(s.ModelPath), expand(s.TokenFile)
		if (s.Temperature != nil && *s.Temperature < 0) || (s.TopP != nil && (*s.TopP <= 0 || *s.TopP > 1)) ||
			(s.TopK != nil && *s.TopK < 1) {
			return fmt.Errorf("servers.%s: temperature must be at least 0, top_p in (0, 1] and top_k at least 1", name)
		}
		switch s.Kind {
		case KindChild:
			if s.Binary == "" || s.ModelPath == "" || s.Ctx <= 0 {
				return fmt.Errorf("servers.%s: a %s needs binary, model_path and ctx", name, KindChild)
			}
			if s.URL != "" || s.TokenFile != "" || s.OnDemand || len(s.Start) > 0 {
				return fmt.Errorf("servers.%s: url, token_file, on_demand and start are for %s", name, KindRemote)
			}
			if (strings.ContainsRune(rawBinary, '/') || strings.ContainsRune(rawBinary, filepath.Separator) || rawBinary == "~") && !filepath.IsAbs(s.Binary) {
				return fmt.Errorf("servers.%s: binary = %q: want an absolute path, one under ~/, or a program name on PATH", name, rawBinary)
			}
			if !filepath.IsAbs(s.ModelPath) {
				return fmt.Errorf("servers.%s: model_path = %q: want an absolute path or one under ~/", name, rawModelPath)
			}
			if s.Model == "" {
				s.Model = strings.TrimSuffix(filepath.Base(s.ModelPath), ".gguf")
			}
			if s.IdleUnload.Duration == 0 {
				s.IdleUnload.Duration = 10 * time.Minute
			}
			if s.IdleExit.Duration == 0 {
				s.IdleExit.Duration = 30 * time.Minute
			}
			if s.IdleExit.Duration < s.IdleUnload.Duration {
				return fmt.Errorf("servers.%s: idle_exit is shorter than idle_unload", name)
			}
		case KindRemote:
			if s.URL == "" {
				return fmt.Errorf("servers.%s: a %s needs url", name, KindRemote)
			}
			if len(s.Start) > 0 && !s.OnDemand {
				return fmt.Errorf("servers.%s: start is for a server with on_demand = true", name)
			}
			if s.Ctx < 0 {
				return fmt.Errorf("servers.%s: ctx is %d; it may not be negative", name, s.Ctx)
			}
			if s.Binary != "" || s.ModelPath != "" || len(s.Args) > 0 || s.AllowDevel {
				return fmt.Errorf("servers.%s: binary, model_path, args and allow_devel are for %s", name, KindChild)
			}
			if s.TokenFile != "" && !filepath.IsAbs(s.TokenFile) {
				return fmt.Errorf("servers.%s: token_file = %q: want an absolute path or one under ~/", name, rawTokenFile)
			}
		case KindOpenAI:
			if s.URL == "" {
				return fmt.Errorf("servers.%s: a %s needs url", name, KindOpenAI)
			}
			if s.Ctx < 0 {
				return fmt.Errorf("servers.%s: ctx is %d; it may not be negative", name, s.Ctx)
			}
			if s.OnDemand || len(s.Start) > 0 || s.Binary != "" || s.ModelPath != "" || len(s.Args) > 0 || s.AllowDevel {
				return fmt.Errorf("servers.%s: a %s takes url, token_file, model and ctx only", name, KindOpenAI)
			}
			if s.TokenFile != "" && !filepath.IsAbs(s.TokenFile) {
				return fmt.Errorf("servers.%s: token_file = %q: want an absolute path or one under ~/", name, rawTokenFile)
			}
		default:
			return fmt.Errorf("servers.%s: kind %q, want %q, %q or %q", name, s.Kind, KindChild, KindRemote, KindOpenAI)
		}
		c.Servers[name] = s
	}
	for name, s := range c.Servers {
		if s.Fallback == "" {
			continue
		}
		f, ok := c.Servers[s.Fallback]
		switch {
		case s.Kind != KindChild:
			return fmt.Errorf("servers.%s: fallback is for a %s", name, KindChild)
		case !ok:
			return fmt.Errorf("servers.%s: fallback = %q names no server", name, s.Fallback)
		case s.Fallback == name || f.Kind == KindChild:
			return fmt.Errorf("servers.%s: fallback = %q; a fallback is another machine's server, not a %s", name, s.Fallback, KindChild)
		}
	}
	if c.Run.Snapshots == nil {
		on := true
		c.Run.Snapshots = &on
	}
	if c.Run.SnapshotMaxBytes < 0 {
		return fmt.Errorf("config: run.snapshot_max_bytes is %d; it can't be negative", c.Run.SnapshotMaxBytes)
	}
	if c.Run.SnapshotMaxBytes == 0 {
		c.Run.SnapshotMaxBytes = 512 << 20
	}
	if c.Run.MaxRequests == 0 {
		c.Run.MaxRequests = 40
	}
	if c.Run.MaxToolCalls == 0 {
		c.Run.MaxToolCalls = 100
	}
	if c.Run.MaxWall.Duration == 0 {
		c.Run.MaxWall.Duration = 30 * time.Minute
	}
	if c.Run.MaxTokens == 0 {
		c.Run.MaxTokens = 2048
	}
	for _, d := range []struct {
		v   *int
		def int
	}{{&c.Run.TurnTokens, 200_000}, {&c.Run.MaxErrors, 8}, {&c.Run.SessionTokens, 2_000_000}, {&c.Run.SessionToolCalls, 1000},
		{&c.Run.SubagentRequests, 20}, {&c.Run.SubagentToolCalls, 50}, {&c.Run.SubagentTokens, 100_000}, {&c.Run.SubagentErrors, 4}} {
		if *d.v == 0 {
			*d.v = d.def
		}
	}
	if c.Run.SubagentWall.Duration == 0 {
		c.Run.SubagentWall.Duration = 10 * time.Minute
	}
	r := c.Run
	if min(r.MaxRequests, r.MaxToolCalls, r.MaxTokens, r.TurnTokens, r.MaxErrors, r.SessionTokens, r.SessionToolCalls, r.SubagentRequests,
		r.SubagentToolCalls, r.SubagentTokens, r.SubagentErrors) < 0 || r.MaxWall.Duration < 0 || r.SubagentWall.Duration < 0 {
		return errors.New("run: a budget is negative")
	}
	if r.BestOf < 0 || r.BestOf > MaxBestOf {
		return fmt.Errorf("run: best_of is %d; it must be 0 to %d", r.BestOf, MaxBestOf)
	}
	if r.FitReplyTokens < 0 || r.FitReplyTokens > 1<<20 {
		return fmt.Errorf("run: fit_reply_tokens is %d; it must be 0 (max_tokens) to %d", r.FitReplyTokens, 1<<20)
	}
	if r.CodeModeHint && !r.CodeMode {
		return errors.New("run: code_mode_hint needs code_mode, which gives the session the run_script it names")
	}
	if c.Run.SummaryRetrieveShare == 0 { // on c.Run: r is a copy
		c.Run.SummaryRetrieveShare, r.SummaryRetrieveShare = DefaultSummaryRetrieveShare, DefaultSummaryRetrieveShare
	}
	if r.SummaryRetrieveShare < 1 || r.SummaryRetrieveShare > 50 {
		return fmt.Errorf("run: summary_retrieve_share is %d; it must be 1 to 50 (percent of the window)", r.SummaryRetrieveShare)
	}
	if r.SummaryRetrieve && !r.Summarize {
		return errors.New("run: summary_retrieve needs summarize: it re-retrieves after a summary")
	}
	if r.SummaryStatements && !r.Summarize {
		return errors.New("run: summary_statements needs summarize: it is how the summary is written")
	}
	if k := c.Ken; k != nil {
		if k.Mode == "" {
			k.Mode = "hybrid"
		}
		switch k.Mode {
		case "bm25", "semantic", "hybrid", "hybrid-rerank":
		default:
			return fmt.Errorf("ken.mode %q, want bm25, semantic, hybrid or hybrid-rerank", k.Mode)
		}
		if k.DenseRetriever == "" && k.Mode != "bm25" {
			k.DenseRetriever = "flat-i8"
		}
		switch k.DenseRetriever {
		case "", "flat", "flat-i8", "flat-binary-i8":
		default:
			return fmt.Errorf("ken.dense_retriever %q, want flat, flat-i8 or flat-binary-i8", k.DenseRetriever)
		}
		rawModelDir := k.ModelDir
		k.ModelDir = expand(k.ModelDir)
		if k.Mode != "bm25" && k.ModelDir == "" {
			return fmt.Errorf("ken.model_dir is required for mode %s (tack passes it to ken explicitly)", k.Mode)
		}
		if k.ModelDir != "" && !filepath.IsAbs(k.ModelDir) {
			return fmt.Errorf("ken.model_dir = %q: want an absolute directory or one under ~/", rawModelDir)
		}
	}
	switch g := c.Daemon.ShutdownGrace; {
	case g.Duration < 0:
		return fmt.Errorf("daemon.shutdown_grace is %s; it may not be negative", g.Duration)
	case !g.Set():
		c.Daemon.ShutdownGrace.Duration = 10 * time.Second
	}
	switch d := c.Daemon.IndexIdle; {
	case d.Duration < 0:
		return fmt.Errorf("daemon.index_idle is %s; it may not be negative", d.Duration)
	case !d.Set():
		c.Daemon.IndexIdle.Duration = 15 * time.Minute
	}
	if s := c.Serve; s != nil {
		if srv, ok := c.Servers[s.Server]; !ok || srv.Kind != KindChild {
			return fmt.Errorf("serve.server = %q: want the name of a %s in [servers]", s.Server, KindChild)
		}
		rawKey := s.KeyFile
		if s.KeyFile = expand(s.KeyFile); s.KeyFile == "" {
			return errors.New("serve.key_file is required: every client of tack serve presents its key")
		}
		if !filepath.IsAbs(s.KeyFile) {
			return fmt.Errorf("serve.key_file = %q: want an absolute path or one under ~/", rawKey)
		}
		switch d := s.IdleUnload.Duration; {
		case d < 0:
			return fmt.Errorf("serve.idle_unload is %s; it must be positive", d)
		case d == 0:
			s.IdleUnload.Duration = 15 * time.Minute
		}
		if s.TimingLock == "" {
			s.TimingLock = "~/.goinfer-timing.lock"
		}
		rawLock := s.TimingLock
		s.TimingLock = expand(s.TimingLock)
		if !filepath.IsAbs(s.TimingLock) {
			return fmt.Errorf("serve.timing_lock = %q: want an absolute path or one under ~/", rawLock)
		}
	}
	// As written: expand cleans the path as text, which would drop the "..".
	if slices.Contains(strings.Split(c.StateDir, string(filepath.Separator)), "..") {
		return fmt.Errorf("state_dir = %q holds \"..\"; name it without (after a symlink the daemon and the sandbox would resolve it differently)", c.StateDir)
	}
	rawState := c.StateDir
	c.StateDir = expand(c.StateDir)
	if c.StateDir != "" && !filepath.IsAbs(c.StateDir) {
		return fmt.Errorf("state_dir = %q: want an absolute directory or one under ~/", rawState)
	}
	return nil
}

// expand replaces a leading ~/ with the home directory.
func expand(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

// ReadToken reads a token file, refusing one other users can read.
func ReadToken(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s is mode %v; a token file must be 0600", path, st.Mode().Perm())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return tok, nil
}

// validateVerify checks [[verify]] and stores each workspace as VerifyCommands matches it.
func (c *Config) validateVerify() error {
	seen := map[string]bool{}
	for i, v := range c.Verify {
		w := expand(v.Workspace)
		if !filepath.IsAbs(w) {
			return fmt.Errorf("verify[%d] workspace = %q: want an absolute directory or one under ~/", i, v.Workspace)
		}
		w = realPath(w)
		if seen[w] {
			return fmt.Errorf("verify[%d] workspace = %q: named twice", i, v.Workspace)
		}
		seen[w] = true
		if len(v.Commands) == 0 && v.Build == "" {
			return fmt.Errorf("verify[%d] (%s): no commands and no build", i, v.Workspace)
		}
		if v.Build != "" && (strings.TrimSpace(v.Build) == "" || strings.ContainsAny(v.Build, "\r\n")) {
			return fmt.Errorf("verify[%d] (%s): build %q is not one command line", i, v.Workspace, v.Build)
		}
		for _, cmd := range v.Commands {
			if strings.TrimSpace(cmd) == "" || strings.ContainsAny(cmd, "\r\n") {
				return fmt.Errorf("verify[%d] (%s): %q is not one command line", i, v.Workspace, cmd)
			}
		}
		c.Verify[i].Workspace = w
	}
	return nil
}

// FileDigest is the SHA-256, in hex, of the config file at path as it is now: Load's Digest for the same bytes.
func FileDigest(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return digest(b), nil
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
