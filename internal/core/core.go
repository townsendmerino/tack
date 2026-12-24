// Package core is the daemon as a library (DESIGN §4.1): it hosts sessions and speaks the protocol (internal/proto)
// over any newline-delimited stream. The daemon serves it on a Unix socket; --no-daemon serves it in-process over a
// pipe (DESIGN §9.1).
package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/townsendmerino/tack/internal/halt"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/snapshot"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/tools"
	"github.com/townsendmerino/tack/internal/trust"
	"github.com/townsendmerino/tack/internal/window"
)

// Options configures a Core.
type Options struct {
	Store   *store.Store
	Version string
	// Usage, when set, answers usage/summary (the daemon's is index.db, usage.Cache); nil reads the logs each time
	// (usage.FromStore).
	Usage UsageTable
	// ClientToken is the daemon's client token (internal/daemon). A connection that presents it at initialize is
	// privileged; a wrong token is refused. Empty means there is no token, and any token presented is wrong.
	ClientToken string
	// Trust is the owner's grants of trust in repositories' own configuration (internal/trust). A session starting in a
	// repository whose .tack/config.toml the owner trusted applies it; with none, no repository configuration is ever
	// applied and workspace/trust is refused.
	Trust *trust.Store
	// Shutdown, when set, is what a privileged daemon/shutdown asks for: the daemon drains (Drain) and exits. It is called
	// once, after the request is answered, and must not block. Without it, daemon/shutdown is refused: no daemon hosts
	// this Core.
	Shutdown func()
	// Servers names the configured model servers, for initialize's capabilities ("goinfer@nobara").
	Servers []string
	// Source returns the model source for a session's model: a role ("main") or a server name. The Core calls it once
	// per name and keeps the result.
	Source func(model string) (models.Source, error)
	// OpenSearcher, when set, opens ken's engine over a workspace root, giving its sessions the search tool, and symbol
	// and edit's symbol form when it is also a tools.Symbols (DESIGN §12, §6.5). The Core opens one per root, shares it
	// between that root's sessions, and closes it in Close when it is an io.Closer.
	OpenSearcher func(ctx context.Context, root string) (tools.Searcher, error)
	Budget       loop.Budget
	// TripwireThreshold is how many counted shell calls hold a session (loop.Config.TripwireLimit): the owner's config.toml [guard], never a
	// repository's. 0 turns the guard off.
	TripwireThreshold int
	// Sampling is every session's sampling (the configured server's).
	Sampling server.Sampling
	// Each session gets its own sweep target, a random sandbox mark and its start time. Halt sweeps every session's
	// target with Sweep (internal/sandbox.Sweep on macOS; nil where commands cannot run). HaltDir, when set, is the
	// state directory where the targets are registered for tack halt (internal/halt.Register).
	Sweep   func(t sandbox.Target, dryRun bool) (sandbox.Report, error)
	HaltDir string
	// Edit makes a session in auto mode able to change its workspace: it returns the session's sandboxed shell and the
	// permission engine that decides each call (cmd/tack: macOS only). Without it, a session asking for auto mode is
	// refused, and every session is read-only.
	Edit func(root string, group sandbox.Target) (EditKit, error)
	// EditTask makes every auto-mode session an edit task (loop.Config.EditTask): tool calls required, ended by done.
	EditTask bool
	// Preflight runs the workspace's build check once in the sandbox before a session's first request, and ends that turn
	// before any request when the environment fails it (loop.Config.Preflight; preflight.go). Sessions that can run
	// commands only, and never a subagent. It changes no request's bytes, so it is not an eval arm setting.
	Preflight bool
	// FitWindow caps every session's tool results at the room its window has left (loop.Config.FitWindow).
	FitWindow bool
	// FitReplyTokens is fit_window's reply allowance (loop.Config.FitReplyTokens); 0 is max_tokens.
	FitReplyTokens int
	// StopRepeats ends a session's turn when one call repeats unchanged (loop.Config.StopRepeats).
	StopRepeats bool
	// Interp asks a supporting server for constrained tool-vote probabilities and attention-layer coverage (loop.Config.Interp).
	Interp bool
	// BanFailedRepeat excludes failed or unchanged-repeat tool calls in the server's constrained grammar (loop.Config.BanFailedRepeat).
	BanFailedRepeat bool
	// SalienceMask ranks non-superseded compaction candidates by per-token full-attention salience density (loop.Config.SalienceMask).
	SalienceMask bool
	// BanRepeatTool excludes the repeated read-only or consecutively failing tool's name for one step (loop.Config.BanRepeatTool).
	BanRepeatTool bool
	// KeepErrorLines keeps the lines that look like errors in a cut tool result (loop.Config.KeepErrorLines).
	KeepErrorLines bool
	// DeathNotes says in a bash result why the command died (loop.Config.DeathNotes).
	DeathNotes bool
	// StopCycles ends a session's turn when a short sequence of calls keeps coming back unchanged (loop.Config.StopCycles).
	StopCycles bool
	// BudgetWarning tells the model once a turn that a per-turn budget is nearly used (loop.Config.BudgetWarning).
	BudgetWarning bool
	// MaskObservations compacts a session's history past 75% of the window (loop.Config.MaskObservations).
	MaskObservations bool
	// Summarize adds compaction's summarizing step (loop.Config.Summarize).
	Summarize bool
	// SummaryStatements has the summarizer write statements (loop.Config.SummaryStatements).
	SummaryStatements bool
	// SummaryInContext writes the summary in one request that extends the conversation (loop.Config.SummaryInContext).
	SummaryInContext bool
	// Subagents gives each session the task tool (tools.Subagent; DESIGN §6.3): a child session in plan mode, with the
	// read-only tools and SubagentBudget, answers one question in the parent's turn. A child gets no task tool.
	Subagents      bool
	SubagentBudget loop.Budget
	// SummaryRetrieve is re-retrieval's share of the window after each summary, 0 for none (loop.Config.SummaryRetrieve).
	SummaryRetrieve int
	// OpenRetrieve, when set, opens an index over a workspace root for SummaryRetrieve alone, for a core without
	// OpenSearcher: it adds no tool, so re-retrieval is the only thing that changes (C12's arm C, calibration §18). The
	// Core opens one per root, at the first session on it, and closes it in Close when it is an io.Closer.
	OpenRetrieve func(ctx context.Context, root string) (tools.Searcher, error)
	// ResultNotes adds the loop's notes to tool results (loop.Config.ResultNotes).
	ResultNotes bool
	// EditMessages makes a failed edit say where the text or the file is instead (tools.Options.EditMessages).
	EditMessages bool
	// InstructionsHead loads the budgeted head of the instruction file instead of the whole file (instructions.go).
	InstructionsHead bool
	// RefuseDuplicateEdits refuses an edit identical to one already applied to the same file this session
	// (tools.Options.RefuseDuplicateEdits).
	RefuseDuplicateEdits bool
	// VerifyDone refuses an edit task's done until a build or test has run since its last change (loop.Config.VerifyDone).
	VerifyDone bool
	// VerifyCommands gives a workspace's own verification commands, from the owner's config (config.Config.VerifyCommands):
	// loop.Config.VerifyCommands for a session in root. Nil gives none.
	VerifyCommands func(root string) []string
	// VerifyBuild gives a workspace's declared build check (config.Config.VerifyBuild), which [run] preflight runs in
	// place of Go's build; never its VerifyCommands, which may be tests. Nil gives none.
	VerifyBuild func(root string) string
	// FixTest makes every session a fix task's (tack fix): the named test's command line is done's check
	// (loop.Config.FixTest). "" for none.
	FixTest string
	// ConfigStale says why the config this core was built from is no longer the config file's, "" while it is: a daemon
	// refuses session/new then (CodeConfigChanged), and daemon/status says so. Running sessions keep the config they
	// started with. Nil checks nothing, as tack run's own core does.
	ConfigStale func() string
	// Profile is the [run] profile the config applied, for daemon/status; display only. A daemon sets it.
	Profile string
	// IndexIdle is how long a workspace's in-memory search, symbol and completion indexes stay open after its last
	// turn ends before Tick closes them; 0 or negative keeps them open until Close. A workspace whose directory is
	// gone is closed at the end of its turn (or on Tick) without waiting. Now is its clock (time.Now when nil).
	IndexIdle time.Duration
	Now       func() time.Time
	// BuildAfterEdit builds the package of each .go file an auto-mode session edits or writes, in its shell, and appends the
	// errors to the result (loop.Config.BuildAfterEdit).
	BuildAfterEdit bool
	// RestateTask quotes the task in the refusal of a done with no change (loop.Config.RestateTask).
	RestateTask bool
	// EditLines gives edit its line form (tools.Options.LineEdits).
	EditLines bool
	// CurrentSymbol gives an auto-mode session's repeated edits whose text is not in the file a note with the current text
	// of the symbol aimed at (tools.Options.CurrentSymbol). Its spans come from the session's symbol index when it has
	// one, else from OpenSpans, opened at the first note; with neither, there is no note.
	CurrentSymbol bool
	// EditTolerances lets a session's edits of .go files that its mode allowed apply where one tolerance places
	// old_string uniquely; an edit any user approval allowed applies exactly what it showed (tools.Options.EditTolerances).
	EditTolerances bool
	// LeanResults cuts whole-file reads and grep shorter (tools.Options.LeanResults; calibration §16.1).
	LeanResults bool
	// RecentlyChanged gives every session the recently_changed tool (tools.Options.RecentlyChanged).
	RecentlyChanged bool
	// History gives every session the history tool over its own log, and points masked stubs and summaries at it
	// (tools.Options.History, loop.Config.History).
	History bool
	// FindRelated gives every session the find_related tool when its searcher can answer it (tools.Options.FindRelated).
	FindRelated bool
	// CompactAtCliff makes the loop react when stuck (loop.Config.CompactAtCliff; calibration §16.2).
	CompactAtCliff bool
	// WidenRepeats widens a repeated whole read or grep (loop.Config.WidenRepeats).
	WidenRepeats bool
	// CodeMode gives every session run_script over its read-only tools (tools.Options.CodeMode).
	CodeMode bool
	// CodeModeHint ends every code-mode session's system prompt with the hint line (loop.Config.CodeModeHint).
	CodeModeHint bool
	// OpenSpans opens a symbol index over a workspace root for CurrentSymbol alone: it adds no tool. The Core opens one per
	// root on first use, shares it between that root's sessions, and closes it in Close when it is an io.Closer.
	OpenSpans func(ctx context.Context, root string) (tools.Symbols, error)
	// InjectContext puts the code ken finds for a session's first prompt into its first message, after the instruction
	// head and before the task (internal/window/inject.go; calibration §13.1). It needs OpenInject.
	InjectContext bool
	// OpenInject opens the index the injection asks, over a workspace root, at the first prompt. The Core closes it
	// after use when it is an io.Closer.
	OpenInject func(ctx context.Context, root string) (window.InjectIndex, error)
	// RepoMap puts the workspace's generated map (internal/window/repomap.go; calibration §13.3) into a session's first
	// message, after the instruction head. It needs OpenRepoMap.
	RepoMap bool
	// Snapshots takes a snapshot of the working tree before each bash call in a session that writes (DESIGN §6.8), in a shadow
	// repository under Store's root, for trees up to SnapshotMaxBytes.
	Snapshots        bool
	SnapshotMaxBytes int64
	// OpenRepoMap opens the index the map reads, over a workspace root, at the first prompt. The Core closes it after
	// use when it is an io.Closer.
	OpenRepoMap func(ctx context.Context, root string) (window.MapIndex, error)
	// WholeInstructions puts the workspace's instruction file, the first of instructionFiles at its root, whole at the
	// end of the session's first message. tack's design loads them by section (DESIGN §7.4, K9); this is the stopgap
	// until that is built, matching what opencode loads.
	WholeInstructions bool
	// SectionSearch adds ken's route to SectionInstructions: before each prompt, ken's hits for the message in the
	// instruction file bring their sections into it (window.Instructions.ForHits). It needs a searcher that is a
	// window.SectionSearcher, and does nothing for a file loaded whole.
	SectionSearch bool
	// SectionInstructions reads the workspace's instruction file by section instead (window.Instructions; DESIGN §2.3):
	// the first message carries what Initial gives, before the task, and each tool call that ran adds the sections it
	// brings in to its result. WholeInstructions wins when both are set.
	SectionInstructions bool
	// Knowledge reads the workspace's .agents/knowledge/ pages (window.Knowledge; ADR-007): the first message carries
	// their index, and a tool call that reads or edits a page's pinned file adds the page to its result, sharing
	// SectionInstructions' budget. WholeInstructions turns it off, as it does SectionInstructions. Measured runs leave
	// it off.
	Knowledge bool
}

// EditKit is what an auto-mode session changes its workspace with.
type EditKit struct {
	Shell  tools.Shell
	Engine *perms.Engine
	// Close releases what the kit holds (the sandbox's temporary directory); Core.Close calls it. nil holds nothing.
	Close func() error
	// Notice is what the kit changed about the commands' environment that the owner should know (GOWORK=off for a
	// go.work the sandbox cannot read), shown once at the session's first turn; "" for nothing.
	Notice string
}

// instructionFiles are the instruction files WholeInstructions looks for at the workspace root, in opencode 1.19.0's
// order (internal/eval/pilot.instructionFiles); the first found is used.
var instructionFiles = []string{"AGENTS.md", "CLAUDE.md", "CONTEXT.md"}

// Core hosts sessions. It is safe for concurrent use by any number of connections.
type Core struct {
	opt Options
	ctx context.Context // turns run under it; cancelling it cancels every running turn

	reopenMu sync.Mutex                  // held while a session is reopened from the store
	listMu   sync.Mutex                  // held while session/list reads the logs
	listed   map[proto.SessionID]*listed // under listMu: what session/list has read of each log
	closed   bool                        // under mu: Close has run; nothing is reopened or made

	mu         sync.Mutex
	sessions   map[proto.SessionID]*session
	sources    map[string]models.Source
	searchers  map[string]*managedSearcher // by workspace root
	retrievers map[string]*managedSearcher // by workspace root (Options.OpenRetrieve)
	spans      map[string]*lazySpans       // by workspace root (Options.OpenSpans)
	completers map[string]*tools.Completer // by workspace root (workspace/complete)
	rootTurns  map[string]int              // active turns per workspace root
	rootActive map[string]time.Time        // last turn or index activity per workspace root
	halted     *proto.DaemonHalted         // non-nil while tack is halted: no new turns
	draining   bool                        // Drain has begun: no new turns
	children   map[*loop.Session]bool      // the subagents running now (Core.subagent): a Drain reaches them too
	started    time.Time

	shutdown sync.Once // Options.Shutdown is called once
}

type session struct {
	// wmu is held from taking the log back to appending to it, by a turn's start and by Halt, and around a turn's
	// end giving it up. So a log taken back is not given up before its append, and what another process wrote while
	// it was idle reaches subscribers before anything appended after it. Taken before mu.
	wmu     sync.Mutex
	mu      sync.Mutex
	id      proto.SessionID
	root    string // the workspace root (workspace/complete)
	log     *store.Log
	hold    *store.Hold // this Core's claim on the session while it has it in memory; released by Close
	loop    *loop.Session
	running bool
	cancel  context.CancelCauseFunc // the running turn's
	// releaseRoot releases the running turn's hold on the workspace root (Core.releaseRoot), once. Set at turn start
	// and called in emitTurn before turn.end is fanned out (or when the turn's goroutine exits without recording
	// turn.end), so a subscriber that hears turn.end never races with the root hold. Under mu.
	releaseRoot func()
	queue       followups // follow-ups waiting for a turn to end (followup.go)

	// beforeAside, when set (tests), runs in appendAside with wmu held, just before the append; an error it returns
	// fails that append as a failed write would, leaving the log as it was.
	beforeAside func(proto.EventType) error

	// steers is the running turn's own steering queue (loop.Session.Steers, a fresh one each turn), which session/steer
	// adds to while running; the turn's goroutine takes what is left of it after Run returns. Under mu.
	steers *loop.SteerQueue
	// ending is the turn that has ended and whose afterTurn has not yet decided what starts next, 0 for none. While it is
	// set, as while running, a queued prompt joins the queue behind the follow-ups already in it. Under mu.
	ending uint64
	// endedAbnormally says ending's turn did not end normally: a prompt queued before its afterTurn has run waits, as
	// the follow-ups queued before its end do. Under mu.
	endedAbnormally bool
	// turn counts the turns started. A turn's goroutine frees the session at its exit only while turn is still its own
	// and the session still running: emitTurn frees it as turn.end goes out, and the next turn may start then.
	turn uint64
	subs map[*subscriber]bool
	// question is the one question the running turn waits on for permission/respond (approver), registered as its
	// permission.requested is emitted (ask). Under mu.
	question  *question
	target    sandbox.Target // what Halt sweeps for this session
	kit       func() error   // the edit kit's Close, or nil
	kitNotice string         // EditKit.Notice, carried by build so setMode can surface it when leaving plan
	// engine is the permission engine the session's commands are decided by, nil in plan. Under mu. A question's editable rules are computed
	// from it (session.ask), the way the loop computes the ones it lists.
	engine *perms.Engine
	// instructions is the instruction file's text for the first prompt (WholeInstructions, SectionInstructions);
	// prompted says it has been. notesFirst puts it before the prompt, which then follows under "Task:" (the budgeted
	// head, instructions.go; the sections); else it follows the prompt.
	instructions string
	notesFirst   bool
	// know is the workspace's knowledge tracker under Knowledge, nil otherwise; a reopened session rebuilds it.
	know *window.Knowledge
	// sectionSearch finds the instruction file's sections for a user message (ken's exact SearchFiles); nil without ken.
	sectionSearch window.SectionSearcher
	// sections is the instruction file's section tracker under SectionInstructions, nil otherwise. A session resumed
	// from its log after loop.Rebuild rebuilds it with Replay over the same events before its next turn.
	sections *window.Instructions
	prompted bool
	// injectRoot is the workspace the first prompt's injection is built over (Options.InjectContext); "" for none.
	injectRoot string
	// mapRoot is the workspace the first prompt's repository map is built over (Options.RepoMap); "" for none.
	mapRoot string
	// mode is the mode the session's loop was built for, after a trusted repository's ceiling; setMode changes it. Under mu.
	mode proto.Mode
}

// subscriber is one connection's subscription to one session. last is the highest persisted seq it has been sent, so
// an event that is both replayed and then emitted live is delivered once.
type subscriber struct {
	conn *conn
	last int64
}

// New returns a Core whose turns run under ctx.
func New(ctx context.Context, opt Options) *Core {
	return &Core{opt: opt, ctx: ctx, sessions: map[proto.SessionID]*session{}, sources: map[string]models.Source{},
		searchers: map[string]*managedSearcher{}, retrievers: map[string]*managedSearcher{}, spans: map[string]*lazySpans{},
		completers: map[string]*tools.Completer{}, rootTurns: map[string]int{}, rootActive: map[string]time.Time{},
		children: map[*loop.Session]bool{}, started: time.Now()}
}

// Close releases the model sources (a supervised child is stopped), each session's edit kit, and each session's log, so
// another process may open it. No turn may be running. It is final: it waits for a reopen in progress, and after it
// no session is reopened or made, so none is left open behind it. Closing again is a no-op.
func (c *Core) Close() error {
	c.reopenMu.Lock()
	defer c.reopenMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	var errs []error
	for _, s := range c.sources {
		errs = append(errs, s.Close())
	}
	for _, s := range c.searchers {
		errs = append(errs, s.Close())
	}
	for _, s := range c.retrievers {
		errs = append(errs, s.Close())
	}
	for _, l := range c.spans {
		errs = append(errs, l.Close())
	}
	for _, s := range c.sessions {
		if s.kit != nil {
			errs = append(errs, s.kit())
		}
		errs = append(errs, s.log.Close(), s.hold.Release())
	}
	if c.opt.HaltDir != "" {
		for id := range c.sessions {
			errs = append(errs, halt.Unregister(c.opt.HaltDir, string(id)))
		}
	}
	c.sessions, c.sources = map[proto.SessionID]*session{}, map[string]models.Source{}
	c.searchers, c.retrievers, c.spans = map[string]*managedSearcher{}, map[string]*managedSearcher{}, map[string]*lazySpans{}
	c.completers, c.rootTurns, c.rootActive = map[string]*tools.Completer{}, map[string]int{}, map[string]time.Time{}
	return errors.Join(errs...)
}

// sendQueue is how many messages a connection holds that its client has not read yet. An event's fan-out runs under
// the session's locks, so it waits for room only fanOutWait: a stuck subscriber costs the session that much, once,
// before it is dropped, and a reader a burst left a moment behind is not. Anything else sent to one client (an answer,
// a subscribe's replay) waits up to sendTimeout, so a long replay reaches a client that reads.
var (
	sendQueue   = 1024
	sendTimeout = 5 * time.Second
	fanOutWait  = 100 * time.Millisecond
	// catchUpWait is how long a connection catching up on a replay may go without a write before a live event gives up
	// on it: longer than a slow client takes to read one message.
	catchUpWait = time.Second
)

// errDropped is a send to a connection that was dropped or has ended.
var errDropped = errors.New("core: the connection was dropped: its client stopped reading")

// conn is one client connection. privileged is set by an initialize that presented the client token; requests on a
// connection are handled in order, so it needs no lock. What is sent goes out in order through one writer.
type conn struct {
	privileged bool
	// attended is set by an initialize on a privileged connection that says a person is at the client (proto.ClientInfo.Attended).
	attended bool
	out      chan any      // what waits to be written
	stopped  chan struct{} // closed when nothing more is written: the connection was dropped, or Serve ended
	stop     sync.Once
	closing  chan struct{} // closed by Serve's end: the writer writes what is queued, then ends
	written  chan struct{} // closed when the writer ends
	closer   io.Closer     // the connection itself, when it can be closed; nil otherwise
	onDrop   func()        // run once, on its own goroutine, when the connection is dropped: Serve unsubscribes it
	// catchingUp is set while what a replay queued is still being written: live events then wait longer for room, so a
	// client reading its replay is not dropped for a full queue it is draining. It ends when the writer reaches
	// catchTarget (the replay's last message written), or at catchUntil (unix nanoseconds, sendTimeout after it began),
	// whichever comes first: a client that reads slowly holds the session to its pace for one sendTimeout at most.
	catchingUp  atomic.Bool
	catchTarget atomic.Int64
	catchUntil  atomic.Int64
	writes      atomic.Int64 // messages written
	// progress is the bytes written, counted as each chunk of a message goes out (progressWriter): a wait tells a client
	// that reads, even one slow to take a large message, from one that does not.
	progress    atomic.Int64
	timeout     time.Duration       // sendTimeout when the connection was made
	fanOutWait  time.Duration       // fanOutWait when the connection was made
	catchUpWait time.Duration       // catchUpWait when the connection was made
	onWait      func(time.Duration) // when set, told each wait offer is about to make: a test reads the wait, not a clock
}

// newConn is a connection writing to w, closed through w when a stuck client is dropped; onDrop, when not nil, runs then.
func newConn(w io.Writer, onDrop func()) *conn {
	cn := &conn{out: make(chan any, sendQueue), stopped: make(chan struct{}), closing: make(chan struct{}),
		written: make(chan struct{}), timeout: sendTimeout, fanOutWait: fanOutWait, catchUpWait: catchUpWait, onDrop: onDrop}
	cn.closer, _ = w.(io.Closer)
	go cn.write(json.NewEncoder(progressWriter{w: w, n: &cn.progress}))
	return cn
}

// flushMark, queued by flush, is closed by the writer once everything queued before it is written.
type flushMark chan struct{}

// write is the connection's writer: each message one line, the protocol's framing.
func (cn *conn) write(enc *json.Encoder) {
	defer close(cn.written)
	for {
		select {
		case v := <-cn.out:
			m, mark := v.(flushMark)
			if !mark && enc.Encode(v) != nil {
				cn.drop()
				return
			}
			// A flush mark counts as written too: catchUp's target counts everything queued. It is counted before it is
			// closed, so a flush that returns sees its own mark in writes.
			if n := cn.writes.Add(1); cn.catchingUp.Load() && n >= cn.catchTarget.Load() {
				cn.catchingUp.Store(false) // the replay is written: live events wait fanOutWait again
			}
			if mark {
				close(m)
			}
		case <-cn.closing:
			for {
				select {
				case v := <-cn.out:
					if m, ok := v.(flushMark); ok {
						close(m)
						continue
					}
					if enc.Encode(v) != nil {
						return
					}
				default:
					return
				}
			}
		case <-cn.stopped:
			return
		}
	}
}

// fanOut sends v as an event's fan-out does, under the session's locks: waiting at most fanOutWait for room. While
// the connection is catching up on a replay it waits longer, until catching up ends, but only while the client is
// reading: each catchUpWait with no bytes written ends the wait, so a client that stopped reading costs the session one
// catchUpWait, once.
func (cn *conn) fanOut(v any) error {
	until := time.Unix(0, cn.catchUntil.Load())
	if cn.catchingUp.Load() && !time.Now().Before(until) {
		cn.catchingUp.Store(false) // its time is up: a slow reader no longer sets the session's pace
	}
	if !cn.catchingUp.Load() {
		return cn.sendWithin(v, cn.fanOutWait)
	}
	for {
		bytes := cn.progress.Load()
		if sent, err := cn.offer(v, min(cn.catchUpWait, max(time.Until(until), 0))); sent || err != nil {
			return err
		}
		if cn.progress.Load() == bytes {
			cn.drop() // no byte written in a catchUpWait: it stopped reading
			return errDropped
		}
		if !time.Now().Before(until) { // still reading, but its time is up: an ordinary wait, as any connection gets
			cn.catchingUp.Store(false)
			return cn.sendWithin(v, cn.fanOutWait)
		}
	}
}

// catchUp marks the connection as draining a replay: what is queued, and more messages about to be, are the replay.
// Catching up lasts until they are written, or sendTimeout from now. It is per connection, not per subscription: a second
// subscribe's replay on one connection starts it again for the connection's other subscriptions too. A client subscribes
// to one session per connection in practice (tack run, the TUI).
func (cn *conn) catchUp(more int) {
	if n := len(cn.out) + more; n > 0 {
		cn.catchTarget.Store(cn.writes.Load() + int64(n))
		cn.catchUntil.Store(time.Now().Add(cn.timeout).UnixNano())
		cn.catchingUp.Store(true)
	}
}

// progressWriter writes to w in chunks of progressChunk bytes, adding each to n: a large message shows progress as it
// goes, not only once it is all written.
type progressWriter struct {
	w io.Writer
	n *atomic.Int64
}

const progressChunk = 64 << 10

func (p progressWriter) Write(b []byte) (int, error) {
	wrote := 0
	for len(b) > 0 {
		k, err := p.w.Write(b[:min(len(b), progressChunk)])
		wrote += k
		p.n.Add(int64(k))
		if err != nil {
			return wrote, err
		}
		b = b[k:]
	}
	return wrote, nil
}

// send queues v for the client, waiting up to sendTimeout for room.
func (cn *conn) send(v any) error { return cn.sendWithin(v, cn.timeout) }

// sendWithin queues v for the client, waiting up to wait for room; a client that has not made room by then is dropped,
// and every later send fails at once.
func (cn *conn) sendWithin(v any, wait time.Duration) error {
	sent, err := cn.offer(v, wait)
	if !sent && err == nil {
		cn.drop()
		return errDropped
	}
	return err
}

// offer queues v for the client if there is room within wait. It says whether it did; err is errDropped for a connection
// already dropped. A wait that runs out drops nothing.
func (cn *conn) offer(v any, wait time.Duration) (bool, error) {
	select {
	case <-cn.stopped:
		return false, errDropped
	default:
	}
	select {
	case cn.out <- v:
		return true, nil
	default:
	}
	if cn.onWait != nil {
		cn.onWait(wait)
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case cn.out <- v:
		return true, nil
	case <-cn.stopped:
		return false, errDropped
	case <-t.C:
		return false, nil
	}
}

// flush waits until everything sent before it is written, the connection is dropped, or sendTimeout passes.
func (cn *conn) flush() {
	m := make(flushMark)
	if cn.send(m) != nil {
		return
	}
	select {
	case <-m:
	case <-cn.stopped:
	case <-time.After(cn.timeout):
	}
}

// drop stops writing and closes the connection, which ends its Serve and so its subscriptions. The client may
// connect again and subscribe from the last seq it heard; the replay gives it what it missed.
func (cn *conn) drop() {
	cn.stop.Do(func() {
		close(cn.stopped)
		if cn.closer != nil {
			_ = cn.closer.Close()
		}
		if cn.onDrop != nil {
			go cn.onDrop() // a drop may run under a session's lock, which unsubscribing takes
		}
	})
}

// finish ends the connection's writing at Serve's end: what is queued is written, for up to sendTimeout, and later
// sends fail at once.
func (cn *conn) finish() {
	close(cn.closing)
	select {
	case <-cn.written:
	case <-time.After(cn.timeout):
		// The writer is stuck in a write. Closing the transport makes it return; a transport core cannot close (no
		// io.Closer) keeps it blocked until the write returns of itself, and nothing is written after.
		cn.drop()
		return
	}
	cn.stop.Do(func() { close(cn.stopped) })
}

// Serve speaks the protocol on rw until it closes or ctx ends. Requests are handled in order.
func (c *Core) Serve(ctx context.Context, rw io.ReadWriter) error {
	var cn *conn
	cn = newConn(rw, func() { c.unsubscribeAll(cn) }) // unsubscribed on a drop, also when rw cannot be closed
	sc := bufio.NewScanner(rw)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	defer cn.finish()
	defer c.unsubscribeAll(cn) // first, so no event is queued for a connection that is ending
	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := sc.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var req proto.Request
		if err := json.Unmarshal(line, &req); err != nil {
			_ = cn.send(proto.Response{JSONRPC: "2.0", ID: json.RawMessage("null"),
				Error: &proto.Error{Code: proto.CodeParseError, Message: err.Error()}})
			continue
		}
		if len(req.ID) == 0 {
			continue // P0 defines no client notifications
		}
		result, perr := c.dispatch(cn, req)
		resp := proto.Response{JSONRPC: "2.0", ID: req.ID}
		if perr != nil {
			resp.Error = perr
		} else if resp.Result, perr = marshal(result); perr != nil {
			resp.Error = perr
		}
		if err := cn.send(resp); err != nil {
			return err
		}
		if req.Method == proto.MethodSessionSubscribe && perr == nil {
			c.replay(cn, req)
		}
		if req.Method == proto.MethodDaemonShutdown && perr == nil {
			cn.flush() // answered first, and written: the shutdown closes this connection
			c.shutdown.Do(func() { go c.opt.Shutdown() })
		}
	}
	return sc.Err()
}

func marshal(v any) (json.RawMessage, *proto.Error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, &proto.Error{Code: proto.CodeInternalError, Message: err.Error()}
	}
	return b, nil
}

func params[T any](req proto.Request) (T, *proto.Error) {
	var p T
	dec := json.NewDecoder(strings.NewReader(string(req.Params)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, &proto.Error{Code: proto.CodeInvalidParams, Message: fmt.Sprintf("%s: %v", req.Method, err)}
	}
	return p, nil
}

func (c *Core) dispatch(cn *conn, req proto.Request) (any, *proto.Error) {
	// Only initialize, which is how a client presents the token, answers without it. Every other method needs a privileged
	// connection: a socket that anything running as the owner can reach (a command the model ran) must not be enough to open a
	// session, in any mode, or to read one.
	if req.Method != proto.MethodInitialize && !cn.privileged {
		return nil, unprivileged(req.Method)
	}
	switch req.Method {
	case proto.MethodInitialize:
		cn.privileged, cn.attended = false, false // a re-initialize starts over, and one that fails for any reason leaves none
		p, perr := params[proto.InitializeParams](req)
		if perr != nil {
			return nil, perr
		}
		c.mu.Lock()
		draining := c.draining
		c.mu.Unlock()
		if draining { // a connection accepted just before the shutdown: the next daemon takes its turns
			return nil, &proto.Error{Code: proto.CodeShuttingDown, Message: "initialize: this daemon is shutting down; connect again to reach the next one"}
		}
		version, ok := proto.Negotiate(p.Protocol, proto.Version)
		if !ok {
			return nil, &proto.Error{Code: proto.CodeInvalidParams,
				Message: fmt.Sprintf("protocol %d is not supported; this daemon speaks %s", p.Protocol, spoken())}
		}
		if p.Token != "" {
			if c.opt.ClientToken == "" || subtle.ConstantTimeCompare([]byte(p.Token), []byte(c.opt.ClientToken)) != 1 {
				return nil, &proto.Error{Code: proto.CodeUnauthorized, Message: "initialize: the client token is wrong; read it again from client.token"}
			}
			cn.privileged = true
			cn.attended = p.Client.Attended // a claim that only a privileged connection may make
		}
		ken := ""
		if c.opt.OpenSearcher != nil {
			ken = "engine"
		}
		return proto.InitializeResult{Daemon: proto.DaemonInfo{Version: c.opt.Version}, Protocol: version,
			Capabilities: proto.Capabilities{Ken: ken, Servers: c.opt.Servers}, Privileged: cn.privileged}, nil
	case proto.MethodSessionNew:
		p, perr := params[proto.SessionNewParams](req)
		if perr != nil {
			return nil, perr
		}
		if perr := c.configRefusal(); perr != nil {
			return nil, perr
		}
		id, err := c.newSession(p)
		var pe *proto.Error
		switch {
		case errors.As(err, &pe):
			return nil, pe // errClosed
		case err != nil:
			return nil, &proto.Error{Code: proto.CodeInvalidParams, Message: err.Error()}
		}
		return proto.SessionNewResult{Session: id}, nil
	case proto.MethodSessionSubscribe:
		p, perr := params[proto.SessionSubscribeParams](req)
		if perr != nil {
			return nil, perr
		}
		s, perr := c.session(p.Session)
		if perr != nil {
			return nil, perr
		}
		return proto.SessionSubscribeResult{Head: s.log.Head()}, nil
	case proto.MethodSessionPrompt:
		p, perr := params[proto.SessionPromptParams](req)
		if perr != nil {
			return nil, perr
		}
		return c.prompt(p)
	case proto.MethodSessionSteer:
		p, perr := params[proto.SessionSteerParams](req)
		if perr != nil {
			return nil, perr
		}
		return c.steer(p)
	case proto.MethodSessionFollowup:
		p, perr := params[proto.SessionFollowupParams](req)
		if perr != nil {
			return nil, perr
		}
		return c.followup(p)
	case proto.MethodSessionCancel:
		p, perr := params[proto.SessionCancelParams](req)
		if perr != nil {
			return nil, perr
		}
		if !cn.privileged {
			return nil, unprivileged(req.Method)
		}
		s, perr := c.session(p.Session)
		if perr != nil {
			return nil, perr
		}
		s.mu.Lock()
		cancel := s.cancel
		s.mu.Unlock()
		if cancel != nil {
			cancel(loop.ErrUserCancel)
		}
		return proto.SessionCancelResult{}, nil
	case proto.MethodSessionFork:
		p, perr := params[proto.SessionForkParams](req)
		if perr != nil {
			return nil, perr
		}
		if !cn.privileged {
			return nil, unprivileged(req.Method)
		}
		return c.fork(p)
	case proto.MethodSessionRelease:
		p, perr := params[proto.SessionReleaseParams](req)
		if perr != nil {
			return nil, perr
		}
		if !cn.privileged || !cn.attended { // only the owner lifts a hold: a person at a client, not a headless one
			return nil, unprivileged(req.Method)
		}
		return c.release(p)
	case proto.MethodSessionSetMode:
		p, perr := params[proto.SessionSetModeParams](req)
		if perr != nil {
			return nil, perr
		}
		if !cn.privileged {
			return nil, unprivileged(req.Method)
		}
		return c.setMode(p)
	case proto.MethodWorkspaceTrust:
		p, perr := params[proto.WorkspaceTrustParams](req)
		if perr != nil {
			return nil, perr
		}
		if !cn.privileged {
			return nil, unprivileged(req.Method)
		}
		return c.trustWorkspace(p)
	case proto.MethodSessionList:
		p, perr := params[proto.SessionListParams](req)
		if perr != nil {
			return nil, perr
		}
		if !cn.privileged {
			return nil, unprivileged(req.Method)
		}
		return c.listSessions(p)
	case proto.MethodWorkspaceComplete:
		p, perr := params[proto.WorkspaceCompleteParams](req)
		if perr != nil {
			return nil, perr
		}
		if !cn.privileged {
			return nil, unprivileged(req.Method)
		}
		return c.complete(p)
	case proto.MethodDaemonStatus:
		if _, perr := params[proto.DaemonStatusParams](req); perr != nil {
			return nil, perr
		}
		return c.status(), nil
	case proto.MethodPermissionRespond:
		p, perr := params[proto.PermissionRespondParams](req)
		if perr != nil {
			return nil, perr
		}
		return c.respond(cn, p)
	case proto.MethodDaemonShutdown:
		if _, perr := params[proto.DaemonShutdownParams](req); perr != nil {
			return nil, perr
		}
		if !cn.privileged {
			return nil, unprivileged(req.Method)
		}
		if c.opt.Shutdown == nil {
			return nil, &proto.Error{Code: proto.CodeInvalidRequest, Message: "daemon/shutdown: no daemon hosts this session core (tack run without --daemon)"}
		}
		return proto.DaemonShutdownResult{}, nil
	case proto.MethodUsageSummary:
		p, perr := params[proto.UsageSummaryParams](req)
		if perr != nil {
			return nil, perr
		}
		return c.usageSummary(p)
	case proto.MethodTraceGet:
		p, perr := params[proto.TraceGetParams](req)
		if perr != nil {
			return nil, perr
		}
		if !cn.privileged {
			return nil, unprivileged(req.Method)
		}
		return c.traceGet(p)
	}
	return nil, &proto.Error{Code: proto.CodeMethodNotFound, Message: "method not found: " + req.Method}
}

// session returns the session named id, reopening it from the store when this Core does not hold it (reopen.go).
func (c *Core) session(id proto.SessionID) (*session, *proto.Error) {
	c.mu.Lock()
	s, ok := c.sessions[id]
	c.mu.Unlock()
	if ok {
		return s, nil
	}
	c.reopenMu.Lock()
	defer c.reopenMu.Unlock()
	c.mu.Lock()
	s, ok = c.sessions[id]
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil, errClosed
	}
	if ok {
		return s, nil // another connection reopened it while this one waited
	}
	if perr := c.configRefusal(); perr != nil { // a reopened session would run with this core's config
		return nil, perr
	}
	s, perr := c.reopen(id)
	if perr != nil {
		return nil, perr
	}
	c.mu.Lock()
	c.sessions[id] = s
	c.mu.Unlock()
	return s, nil
}

func (c *Core) source(model string) (models.Source, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.sources[model]; ok {
		return s, nil
	}
	s, err := c.opt.Source(model)
	if err != nil {
		return nil, err
	}
	c.sources[model] = s
	return s, nil
}

func (c *Core) newSession(p proto.SessionNewParams) (proto.SessionID, error) {
	// Held throughout, as a reopen holds it, so a Close waits for the session being made and closes it with the rest.
	c.reopenMu.Lock()
	defer c.reopenMu.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return "", errClosed
	}
	if madeHook != nil {
		madeHook()
	}
	switch p.Mode {
	case proto.ModeAsk, proto.ModePlan, proto.ModeEdits, proto.ModeAuto:
	default:
		return "", fmt.Errorf("mode %q", p.Mode)
	}
	if p.Mode == proto.ModeAuto && !p.Confirmed {
		return "", errors.New("a session in auto mode needs the owner's confirmation (confirmed: true): the -mode flag, his own config.toml, or an edit task he started")
	}
	root := p.Workspace
	if rest, ok := strings.CutPrefix(root, "~/"); ok {
		home, _ := os.UserHomeDir()
		root = filepath.Join(home, rest)
	}
	ws, err := tools.NewWorkspace(root)
	if err != nil {
		return "", err
	}
	// The source and ken are opened before the log, so a session that cannot run leaves no log behind; open finds them
	// cached.
	if _, err := c.source(p.Model); err != nil {
		return "", err
	}
	if _, err := c.searcher(ws.Root()); err != nil {
		return "", fmt.Errorf("ken: %w", err)
	}
	id := store.NewSessionID(time.Now())
	log, hold, err := c.opt.Store.CreateHeld(id)
	if err != nil {
		return "", err
	}
	discard := func() {
		c.opt.Store.Discard(log) // a session that could not be made leaves no log
		hold.Release()
	}
	// The session starts in the stricter of the mode asked for and a trusted repository's ceiling (DESIGN §6.6); session.created
	// records the mode it got.
	created := proto.SessionCreated{Workspace: ws.Root(), Model: p.Model, Mode: c.clampMode(ws.Root(), p.Mode)}
	if _, err := log.Append(proto.EvSessionCreated, 0, created); err != nil {
		discard()
		return "", err
	}
	s, err := c.open(id, log, ws, created, nil)
	if err != nil {
		discard()
		return "", err
	}
	s.hold = hold
	c.mu.Lock() // Close waits for the reopen lock this holds, so it has not run
	c.sessions[id] = s
	c.mu.Unlock()
	_ = s.log.Idle() // until its first prompt: another process may write it meanwhile
	return id, nil
}

// open makes the session over its log, as session/new does and a reopen does: the model source, ken, the tools, the
// edit kit in auto mode, the sweep target, and the loop. history is a reopened session's events, nil for a new one;
// a session whose log has a user.message has been prompted, so the first prompt's additions are not made again.
func (c *Core) open(id proto.SessionID, log *store.Log, ws *tools.Workspace, created proto.SessionCreated, history []proto.Event) (*session, error) {
	return c.build(id, log, ws, created, history, nil)
}

// build is open, and also the rebuild of a live session for another mode (setMode): with bind set, the loop it makes reports to
// bind and its sandbox target is bind's, and the session it returns is only a carrier of the new loop, kit and instruction state,
// which the caller moves onto bind. Nothing of bind is touched, no sweep target is registered and none dropped, so a rebuild that
// fails leaves bind as it was.
func (c *Core) build(id proto.SessionID, log *store.Log, ws *tools.Workspace, created proto.SessionCreated, history []proto.Event, bind *session) (*session, error) {
	// A log is data: a session whose mode is not one of the four is refused, never read as a mode that lets it change files.
	// Every mode but plan gets the edit tools below, so this check is what keeps an empty or mistyped mode out of them.
	if !created.Mode.Valid() {
		return nil, fmt.Errorf("session.created names the mode %q, which is not plan, ask, edits or auto", created.Mode)
	}
	// A trusted repository's ceiling applies to a session as it is opened, not only as it is created, so one made before its
	// repository was trusted, or before the ceiling was set, does not reopen above it. session.created keeps the mode recorded.
	created.Mode = c.clampMode(ws.Root(), created.Mode)
	src, err := c.source(created.Model)
	if err != nil {
		return nil, err
	}
	ms, err := c.searcher(ws.Root())
	if err != nil {
		return nil, fmt.Errorf("ken: %w", err)
	}
	var (
		searcher      tools.Searcher
		symbols       tools.Symbols
		sectionSearch window.SectionSearcher
	)
	if ms != nil {
		searcher, symbols, sectionSearch = ms, ms.symbols(), ms.sections()
	}
	retrieve := searcher // what re-retrieval searches: ken's engine, or without it an index of its own
	if retrieve == nil && c.opt.SummaryRetrieve > 0 && c.opt.OpenRetrieve != nil {
		if retrieve, err = c.retriever(ws.Root()); err != nil {
			return nil, fmt.Errorf("summary_retrieve's index: %w", err)
		}
	}
	repoEnv, repoEv, repoNotice := c.repoConfig(ws.Root()) // the repository's own configuration, when the owner trusts it
	prompted := slices.ContainsFunc(history, func(ev proto.Event) bool { return ev.Type == proto.EvUserMessage })
	s := &session{id: id, root: ws.Root(), log: log, subs: map[*subscriber]bool{}, target: sandbox.Target{Mark: sandbox.NewMark("s"), Since: time.Now()},
		prompted: prompted, mode: created.Mode, queue: followupsFrom(history)}
	rebuilding := bind != nil
	if !rebuilding {
		bind = s
		if c.opt.HaltDir != "" {
			if err := halt.Register(c.opt.HaltDir, string(id), s.target); err != nil {
				return nil, err
			}
		}
	} else {
		s.target = bind.target // the same session: the same processes to sweep
	}
	unreg := func() { // a session that is not made after all drops its sweep target; a rebuild's was never its own
		if !rebuilding {
			c.unregister(id)
		}
	}
	if c.opt.InjectContext && c.opt.OpenInject != nil && !prompted {
		s.injectRoot = ws.Root()
	}
	if c.opt.RepoMap && c.opt.OpenRepoMap != nil && !prompted {
		s.mapRoot = ws.Root()
	}
	var ownLog tools.HistoryReader // the history tool's source: this session's own log, and no other (Options.History)
	if c.opt.History {
		ownLog = func() ([]proto.Event, error) { return c.opt.Store.Events(id, 0) }
	}
	var blobs tools.BlobReader
	if (c.opt.History || c.opt.CodeMode) && c.opt.Store != nil {
		blobs = c.opt.Store.Blobs
	}
	ro := tools.Options{Searcher: searcher, Symbols: symbols, LeanResults: c.opt.LeanResults, RecentlyChanged: c.opt.RecentlyChanged,
		FindRelated: c.opt.FindRelated, CodeMode: c.opt.CodeMode, History: ownLog, Blobs: blobs, Todos: c.opt.History}
	to := ro // the session's tools; auto mode widens them
	cfg := loop.Config{Source: src, Tools: tools.New(ro), ReadLines: ro.WholeReadLines(), WS: ws, Log: log,
		Blobs: c.opt.Store.Blobs, Budget: c.opt.Budget, Sampling: c.opt.Sampling, Emit: bind.emitTurn, Record: bind.recordTurn, FitWindow: c.opt.FitWindow, FitReplyTokens: c.opt.FitReplyTokens, StopRepeats: c.opt.StopRepeats, KeepErrorLines: c.opt.KeepErrorLines, DeathNotes: c.opt.DeathNotes, StopCycles: c.opt.StopCycles, BudgetWarning: c.opt.BudgetWarning, MaskObservations: c.opt.MaskObservations, Summarize: c.opt.Summarize, SummaryStatements: c.opt.SummaryStatements, SummaryInContext: c.opt.SummaryInContext, History: c.opt.History, SummaryRetrieve: c.opt.SummaryRetrieve, Searcher: retrieve, CompactAtCliff: c.opt.CompactAtCliff, WidenRepeats: c.opt.WidenRepeats, ResultNotes: c.opt.ResultNotes,
		VerifyDone: c.opt.VerifyDone, RestateTask: c.opt.RestateTask, TripwireLimit: c.opt.TripwireThreshold,
		CodeModeHint: c.opt.CodeModeHint, Interp: c.opt.Interp, BanFailedRepeat: c.opt.BanFailedRepeat, SalienceMask: c.opt.SalienceMask, BanRepeatTool: c.opt.BanRepeatTool}
	if c.opt.VerifyCommands != nil {
		cfg.VerifyCommands = c.opt.VerifyCommands(ws.Root())
	}
	cfg.FixTest = c.opt.FixTest
	cfg.Approve = approver{bind} // questions wait for permission/respond while a privileged client watches
	// Every mode but plan gets the edit tools, the shell and the permission engine; the engine decides per mode what asks
	// (perms.Engine.Decide). Plan is read-only, with neither.
	kitNotice := "" // EditKit.Notice, shown with the first turn's other notices
	if created.Mode != proto.ModePlan {
		if c.opt.Edit == nil {
			unreg()
			return nil, fmt.Errorf("%s mode changes the workspace, and this tack has no sandbox to run its commands in", created.Mode)
		}
		kit, err := c.opt.Edit(ws.Root(), s.target)
		if err != nil {
			unreg()
			return nil, fmt.Errorf("%s mode: %w", created.Mode, err)
		}
		kitNotice = kit.Notice
		s.kitNotice = kit.Notice
		to = tools.Options{Searcher: searcher, Symbols: symbols, Write: true, Shell: kit.Shell, Done: c.opt.EditTask,
			EditMessages: c.opt.EditMessages, RefuseDuplicateEdits: c.opt.RefuseDuplicateEdits, LineEdits: c.opt.EditLines,
			CurrentSymbol: c.currentSymbol(ws.Root(), symbols), EditTolerances: c.opt.EditTolerances, LeanResults: c.opt.LeanResults,
			RecentlyChanged: c.opt.RecentlyChanged, FindRelated: c.opt.FindRelated, CodeMode: c.opt.CodeMode,
			History: ownLog, Blobs: blobs, Todos: c.opt.History}
		cfg.Tools = tools.New(to)
		if kit.Engine != nil {
			kit.Engine.EnvExtra = repoEnv // the extra variables the owner trusted the repository to add to its commands
		}
		cfg.Perms, cfg.Mode, cfg.EditTask = kit.Engine, created.Mode, c.opt.EditTask
		cfg.BuildAfterEdit, cfg.Shell = c.opt.BuildAfterEdit, kit.Shell
		if c.opt.Preflight && created.Parent == "" {
			cfg.Preflight = preflightCheck(kit.Shell, ws.Root(), c.verifyBuild(ws.Root()))
		}
		s.kit = kit.Close
		s.engine = kit.Engine
		root := ws.Root()
		cfg.Changed = func() (bool, error) { return workspaceChanged(root) }
		if c.opt.Snapshots {
			cfg.Snapshots = snapshot.New(c.opt.Store.Root(), root, c.opt.SnapshotMaxBytes)
		}
	}
	switch {
	case created.Parent != "": // a child: its own budget, and no task of its own (depth 1)
		cfg.Budget = c.opt.SubagentBudget
	case c.opt.Subagents:
		to.Subagent = c.subagent(id, ws, created)
		cfg.Tools = tools.New(to)
	}
	// notices are for the owner at a new session's first turn: the repository's, the edit kit's, and the scan's warnings
	// about what loads into the first prompt (window.ScanNotice); "" for none.
	var notices []string
	if history == nil {
		notices = append(notices, repoNotice, kitNotice)
		if repoEv != nil { // a reopened session's log has it already
			if _, err := log.Append(proto.EvRepoTrusted, 0, *repoEv); err != nil {
				unreg()
				if s.kit != nil {
					s.kit()
				}
				return nil, err
			}
		}
	}
	switch {
	case prompted: // the instructions joined the first prompt, which the log holds
	case c.opt.WholeInstructions && c.opt.InstructionsHead:
		if name, content, note := readInstructionFileScanned(ws.Root()); name != "" {
			s.instructions, s.notesFirst = instructionHead(name, content, servedWindow(c.ctx, src)), true
			notices = append(notices, note)
		}
	case c.opt.WholeInstructions:
		var note string
		s.instructions, note = readInstructions(ws.Root())
		notices = append(notices, note)
	}
	// Sections and knowledge pages are tracked in a resumed session too: its tool calls still bring them in. Its first
	// message, which the log holds, is not built again.
	if (c.opt.SectionInstructions || c.opt.Knowledge) && !c.opt.WholeInstructions {
		w := servedWindow(c.ctx, src)
		budget := window.NewBudget(w)
		var parts []string
		var loads multiSections
		// The knowledge index is priced first, at its own small cap, so the instruction file gets what is left and the
		// two together stay in the budget; in the message the instructions come first.
		index, wholeFile := "", false // wholeFile: the instruction file is loaded whole
		var know *window.Knowledge
		if c.opt.Knowledge {
			pages, err := window.LoadPages(ws.Root())
			if err != nil {
				unreg()
				if s.kit != nil {
					s.kit()
				}
				return nil, fmt.Errorf("knowledge pages: %w", err)
			}
			for _, p := range pages {
				notices = append(notices, p.Notice)
			}
			if len(pages) > 0 {
				know = window.NewKnowledge(ws.Root(), pages, w, budget)
				if prompted {
					// A reopened session's tracker is rebuilt from its log before anything is priced: first its index
					// as logged, with each page's freshness as the session judged it; what it loaded comes after the
					// instruction file is sized, so the file sees the budget a new session's did.
					if err := know.ReplayIndex(history); err != nil {
						unreg()
						if s.kit != nil {
							s.kit()
						}
						return nil, err
					}
				} else {
					index = know.Index()
				}
			}
		}
		if c.opt.SectionInstructions {
			if name, content, note := readInstructionFileScanned(ws.Root()); name != "" {
				notices = append(notices, note)
				in := window.NewInstructions(name, content, budget)
				if first := in.Initial(); first != "" { // with no room at all, Initial gives nothing
					parts = append(parts, first)
				}
				loads, wholeFile = append(loads, in), in.Whole()
				s.sections = in
				s.sectionSearch = sectionSearch
			}
		}
		if know != nil && prompted {
			if err := know.ReplayNotes(history); err != nil {
				unreg()
				if s.kit != nil {
					s.kit()
				}
				return nil, err
			}
		}
		if know != nil {
			if index != "" {
				parts = append(parts, index)
			}
			loads = append(loads, know)
			s.know = know
		}
		if len(parts) > 0 && !prompted {
			// A whole file alone follows the task, as WholeInstructions puts it; sections and the knowledge index are notes
			// before it.
			s.instructions, s.notesFirst = strings.Join(parts, "\n\n"), !(wholeFile && len(parts) == 1)
		}
		if len(loads) > 0 {
			cfg.Sections = loads
		}
	}
	if !prompted { // a reopened session's first message, and its warning, are in its log
		cfg.Notices = slices.DeleteFunc(notices, func(n string) bool { return n == "" })
	}
	if history == nil {
		s.loop = loop.New(cfg)
		return s, nil
	}
	// A reopened session's section tracker is rebuilt from its log, so what is already in its window is not loaded
	// again; its knowledge tracker was rebuilt as it was made, before anything was priced. Each takes back only its own
	// share of the budget they share.
	if s.sections != nil {
		if err = s.sections.Replay(history); err != nil {
			unreg()
			if s.kit != nil {
				s.kit()
			}
			return nil, err
		}
	}
	if s.loop, err = loop.Resume(cfg, history); err != nil {
		unreg()
		if s.kit != nil {
			s.kit()
		}
		return nil, err
	}
	return s, nil
}

// recordTurn is the loop's Record: it holds wmu across each event the turn records, its append and its fan-out
// (emitTurn). Halt's records (recordAside) and the next turn's first take wmu too, so each lands wholly before or
// wholly after a turn's event. emit skips an event at or below a subscriber's last seq, so a higher seq that went out
// first would drop the lower one for every live subscriber. A turn.end frees the session inside the bracket.
func (s *session) recordTurn(typ proto.EventType, record func() error) error {
	if h := turnEndHook.Load(); h != nil && typ == proto.EvTurnEnd {
		(*h)()
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return record()
}

// emitTurn is the loop's Emit. A turn.end, which comes only through recordTurn with wmu held, frees the session before
// any subscriber hears it: turn.end is a client's signal that it may prompt again, so a prompt sent on it is never
// refused as busy. Foreign events, another process's turn.end among them, go through emit.
func (s *session) emitTurn(ev proto.Event) {
	if h := emitHook.Load(); h != nil {
		(*h)(ev)
	}
	if ev.Type != proto.EvTurnEnd {
		s.emit(ev)
		return
	}
	// Release the workspace root hold before turn.end reaches any subscriber, so once a client hears turn.end the
	// workspace is no longer pinned by this turn and its idle timestamp is already stamped. Done outside s.mu to
	// keep the lock order c.mu before s.mu.
	s.mu.Lock()
	release := s.releaseRoot
	s.releaseRoot = nil
	s.mu.Unlock()
	if release != nil {
		release()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		stop := ""
		if v, err := ev.Decode(); err == nil {
			stop = v.(proto.TurnEnd).StopReason
		}
		s.endTurn(normalStop(stop))
	}
	s.fanOut(ev)
}

// endTurn frees the session as its running turn ends, under s.mu, with wmu held: the log lets go, ending names the
// turn until its afterTurn has run, and an end that is not normal marks every follow-up queued so far waiting. Under
// wmu, that is exactly those the log holds before the turn's end, as followupsFrom reads them back.
func (s *session) endTurn(normal bool) {
	_ = s.log.Idle() // between turns another process may write the log (tack rewind)
	s.running, s.cancel, s.releaseRoot = false, nil, nil
	s.ending, s.endedAbnormally = s.turn, !normal
	if !normal {
		s.queue.wait()
	}
}

// emit fans an event out to the session's subscribers.
func (s *session) emit(ev proto.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ev.Type == proto.EvPermissionRequested {
		s.ask(ev) // before any subscriber sees it, so no answer can come first
	}
	s.fanOut(ev)
}

// fanOut is emit's body; the caller holds s.mu.
func (s *session) fanOut(ev proto.Event) {
	for sub := range s.subs {
		if ev.Seq != 0 {
			if ev.Seq <= sub.last {
				continue
			}
			sub.last = ev.Seq
		}
		_ = sub.conn.fanOut(notification(s.id, ev))
	}
}

func notification(id proto.SessionID, ev proto.Event) proto.Request {
	p, _ := json.Marshal(proto.SessionEventParams{Session: id, Event: ev})
	return proto.Request{JSONRPC: "2.0", Method: proto.MethodSessionEvent, Params: p}
}

// replay sends a new subscriber the persisted events from from_seq, then registers it for live ones. The log so far
// goes out without the session's lock, so a slow client's long replay holds up no turn. Then, under the lock, what was
// appended meanwhile goes out and the subscriber is registered, so no event falls between the two: one appended after
// the first read is in the store for the second, and its live fan-out, if it comes later, is skipped by seq. A
// connection dropped before it is registered is not registered: its unsubscribe may already have run.
// Live-only events (seq 0, assistant.delta) emitted before it is registered never reach it; the persisted message
// that follows them does.
func (c *Core) replay(cn *conn, req proto.Request) {
	p, _ := params[proto.SessionSubscribeParams](req)
	s, perr := c.session(p.Session)
	if perr != nil {
		return
	}
	sub := &subscriber{conn: cn, last: max(p.FromSeq-1, 0)} // nothing before from_seq, replayed or live
	evs, _ := c.opt.Store.Events(s.id, p.FromSeq)
	for _, ev := range evs {
		if cn.send(notification(s.id, ev)) != nil {
			return // dropped
		}
		sub.last = ev.Seq
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hadSub := false
	for old := range s.subs {
		if old.conn == cn {
			sub.last = max(sub.last, old.last)
			delete(s.subs, old)
			hadSub = true
		}
	}
	more, _ := c.opt.Store.Events(s.id, sub.last+1)
	cn.catchUp(len(more)) // phase one may have filled the queue; phase two's events are the replay too
	for _, ev := range more {
		if cn.fanOut(notification(s.id, ev)) != nil {
			if hadSub {
				s.endUnwatched()
			}
			return
		}
		sub.last = ev.Seq
	}
	select {
	case <-cn.stopped:
		if hadSub {
			s.endUnwatched()
		}
		return // dropped before it was registered: nothing would unsubscribe it
	default:
	}
	s.subs[sub] = true
}

func (c *Core) unsubscribeAll(cn *conn) {
	c.mu.Lock()
	ss := make([]*session, 0, len(c.sessions))
	for _, s := range c.sessions {
		ss = append(ss, s)
	}
	c.mu.Unlock()
	for _, s := range ss {
		s.mu.Lock()
		for sub := range s.subs {
			if sub.conn == cn {
				delete(s.subs, sub)
			}
		}
		s.endUnwatched() // a question its last watcher left has no one to answer it
		s.mu.Unlock()
	}
}

func (c *Core) prompt(p proto.SessionPromptParams) (any, *proto.Error) {
	s, perr := c.session(p.Session)
	if perr != nil {
		return nil, perr
	}
	var text strings.Builder
	for _, b := range p.Content {
		if b.Type != "text" {
			return nil, &proto.Error{Code: proto.CodeInvalidParams, Message: "content type " + b.Type + " is not supported yet"}
		}
		text.WriteString(b.Text)
	}
	if p.Queue { // a follow-up, when a turn is running (followup.go), refused first as a prompt would be
		if strings.TrimSpace(text.String()) == "" {
			return nil, &proto.Error{Code: proto.CodeInvalidParams, Message: "a follow-up needs text"}
		}
		if perr := c.refusesTurns(s); perr != nil {
			return nil, perr
		}
		if id, err := s.queueFollowup(p.Content, true, false); err != nil {
			return nil, queueError(s, err)
		} else if id != "" {
			return proto.SessionPromptResult{Followup: id}, nil
		}
	}
	// Hold the workspace root across pre-prompt index work and the running turn so an idle sweep never closes it mid-turn.
	c.holdRoot(s.root)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { c.releaseRoot(s.root) }) }
	turnStarted := false
	defer func() {
		if !turnStarted {
			release()
		}
	}()
	// The injection is built before any lock is taken: opening ken's index takes seconds.
	s.mu.Lock()
	injectRoot, mapRoot := "", ""
	if !s.prompted {
		injectRoot, mapRoot = s.injectRoot, s.mapRoot
	}
	s.mu.Unlock()
	inject := ""
	if injectRoot != "" {
		var err error
		if inject, err = c.injection(injectRoot, text.String()); err != nil {
			return nil, &proto.Error{Code: proto.CodeInternalError, Message: "inject_context: " + err.Error()}
		}
	}
	repoMap := ""
	if mapRoot != "" {
		var err error
		if repoMap, err = c.repoMap(mapRoot); err != nil {
			return nil, &proto.Error{Code: proto.CodeInternalError, Message: "repo_map: " + err.Error()}
		}
	}
	// The instruction file's sections for this message, through ken (DESIGN §2.3), are found before any lock is taken:
	// a search can take a moment. One that fails brings none: the tool calls' sections still come. A prompt the checks
	// below will refuse (a halt, a drain, a turn already running) is not searched for: a first look here, under the
	// locks, spares that search, and the checks below still decide.
	c.mu.Lock()
	refused := c.halted != nil || c.draining
	c.mu.Unlock()
	s.mu.Lock()
	refused = refused || s.running
	s.mu.Unlock()
	var paths [][]string
	if !refused && c.opt.SectionSearch && s.sections != nil && !s.sections.Whole() && s.sectionSearch != nil {
		paths, _ = s.sectionSearch.SectionPaths(c.ctx, text.String(), sectionHits, s.sections.Name())
	}
	// c.mu is held from the halt check until the turn's cancel is in place, so a Halt cannot fall between them.
	c.mu.Lock()
	if h := c.halted; h != nil {
		c.mu.Unlock()
		return nil, &proto.Error{Code: proto.CodeHalted, Message: (&halt.Halted{DaemonHalted: *h}).Error() + "; run tack resume"}
	}
	if c.draining {
		c.mu.Unlock()
		return nil, &proto.Error{Code: proto.CodeShuttingDown, Message: "the daemon is shutting down; prompt again once it has restarted"}
	}
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		c.mu.Unlock()
		if p.Queue { // a turn started since the check above: queue it, never busy, or start it if that turn is gone already
			if id, err := s.queueFollowup(p.Content, true, false); err != nil {
				return nil, queueError(s, err)
			} else if id != "" {
				return proto.SessionPromptResult{Followup: id}, nil
			}
			return c.prompt(p)
		}
		return nil, &proto.Error{Code: proto.CodeBusy, Message: "a turn is already running in " + string(s.id)}
	}
	ctx, cancel := context.WithCancelCause(c.ctx)
	s.turn++
	turn := s.turn
	// The turn's own steering queue exists before running is set, under the same lock, so a session/steer that sees the
	// turn running always has its queue (Core.steer) and never an earlier turn's.
	steers := &loop.SteerQueue{}
	s.steers = steers
	s.running, s.cancel, s.releaseRoot = true, cancel, release
	// The instructions, the map and the injection join the first message itself, so the log holds exactly what the model
	// was sent. Map and injection sit after the head and before the task, so the message still ends with the task.
	// The sections ken found go last before the task, so the message still ends with it and Replay finds their note's
	// end at window.MessageTask.
	statement := text.String()
	hits := ""
	if len(paths) > 0 {
		hits = s.sections.ForHits(paths)
	}
	switch {
	case s.prompted:
		if hits != "" {
			text.Reset()
			text.WriteString(strings.Trim(hits, "\n") + window.MessageTask + statement)
		}
	case s.notesFirst && s.instructions != "":
		text.Reset()
		text.WriteString(s.instructions)
		for _, part := range []string{repoMap, inject, strings.Trim(hits, "\n")} {
			if part != "" {
				text.WriteString("\n\n" + part)
			}
		}
		text.WriteString(window.MessageTask + statement)
	case repoMap != "" || inject != "":
		text.Reset()
		for _, part := range []string{repoMap, inject} {
			if part != "" {
				text.WriteString(part + "\n\n")
			}
		}
		text.WriteString(headTaskLabel + statement)
		if s.instructions != "" {
			text.WriteString("\n\n" + s.instructions)
		}
	case s.instructions != "":
		text.WriteString("\n\n" + s.instructions)
	}
	s.mu.Unlock()
	c.mu.Unlock()
	// Take the log back first, and pass on what another process wrote while it was idle (tack rewind's event), so
	// subscribers see it before this turn's own events. The loop needs nothing from it: a rewind changes files, and
	// edit checks a file's current text against what the model saw.
	s.wmu.Lock()
	foreign, err := s.log.Wake()
	if err == nil {
		for _, ev := range foreign {
			s.emit(ev)
		}
	}
	var seq int64
	if err == nil {
		s.loop.UseSteers(steers)
		seq, err = s.loop.Start(text.String())
	}
	s.mu.Lock()
	if err != nil {
		s.running, s.cancel, s.releaseRoot = false, nil, nil
		_ = s.log.Idle()
	} else {
		// Only once the user.message is logged: a prompt refused here added nothing, so the next one is still the
		// first. s.running kept any other prompt out until now.
		s.prompted = true
	}
	s.mu.Unlock()
	s.wmu.Unlock()
	if err != nil {
		cancel(nil)
		if errors.Is(err, loop.ErrHeld) {
			return nil, &proto.Error{Code: proto.CodeHeld, Message: "the session is held for the owner's review; the owner releases it from the TUI (/release)"}
		}
		if errors.Is(err, store.ErrLogBusy) { // tack rewind, or another tack process, is writing it between turns
			return nil, &proto.Error{Code: proto.CodeBusy, Message: fmt.Sprintf("session %s's log is open in another tack process; prompt again when it is done", s.id)}
		}
		return nil, &proto.Error{Code: proto.CodeInternalError, Message: err.Error()}
	}
	// A source that has to start or load first (an on-demand server) says how it stands; subscribers hear it live, for
	// the status line's "loading model on nobara" (DESIGN §8.2, §10).
	tctx := models.WithStatus(ctx, func(server, state, msg string) {
		if ev, err := proto.NewEvent(0, time.Now(), proto.EvModelStatus, 0, proto.ModelStatus{Server: server, State: state, Message: msg}); err == nil {
			s.emit(ev)
		}
	})
	turnStarted = true
	go func() {
		defer release()
		stop, _ := s.loop.Run(tctx)
		cancel(nil)
		// A turn whose turn.end was recorded was freed as it went out (emitTurn), and the next turn may already be running.
		// One that recorded none (its append failed) is freed here. Under wmu, so not between a Halt's wake and append;
		// and under s.mu with the end of running, so a Halt never sees a turn that has let its log go, nor idles one that
		// has not.
		s.wmu.Lock()
		s.mu.Lock()
		if s.running && s.turn == turn {
			s.endTurn(false) // no turn.end: a reopen reads the turn as not ending normally, and so does this
		}
		s.mu.Unlock()
		s.wmu.Unlock()
		release()
		c.afterTurn(s, stop, turn, steers.Take())
	}()
	return proto.SessionPromptResult{Seq: seq}, nil
}

// queueError is a follow-up that could not be recorded, as the client hears it: busy while another tack process writes
// the session's log, as a prompt is.
func queueError(s *session, err error) *proto.Error {
	if errors.Is(err, store.ErrLogBusy) {
		return &proto.Error{Code: proto.CodeBusy, Message: fmt.Sprintf("session %s's log is open in another tack process; queue it again when it is done", s.id)}
	}
	return &proto.Error{Code: proto.CodeInternalError, Message: "queueing the follow-up: " + err.Error()}
}

// refusesTurns is why no turn may start in s now, nil when one may: the daemon halted or draining, or the session held.
// A queued prompt is checked against it before it joins the queue, so a follow-up is never accepted that no turn could
// run; prompt's own checks below still decide for a turn that starts.
func (c *Core) refusesTurns(s *session) *proto.Error {
	c.mu.Lock()
	h, draining := c.halted, c.draining
	c.mu.Unlock()
	switch {
	case h != nil:
		return &proto.Error{Code: proto.CodeHalted, Message: (&halt.Halted{DaemonHalted: *h}).Error() + "; run tack resume"}
	case draining:
		return &proto.Error{Code: proto.CodeShuttingDown, Message: "the daemon is shutting down; prompt again once it has restarted"}
	case s.loop.Held():
		return &proto.Error{Code: proto.CodeHeld, Message: "the session is held for the owner's review; the owner releases it from the TUI (/release)"}
	}
	return nil
}

// searcher returns the root's search engine, opening it on first use; nil when ken is not configured.
func (c *Core) searcher(root string) (*managedSearcher, error) {
	if c.opt.OpenSearcher == nil {
		return nil, nil
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	c.rootActive[root] = c.now()
	m, ok := c.searchers[root]
	if !ok {
		m = newManagedSearcher(c.ctx, root, c.opt.OpenSearcher, c.now)
		c.searchers[root] = m
	}
	c.mu.Unlock()
	if err := m.ensureOpen(); err != nil {
		return nil, err
	}
	return m, nil
}

// retriever returns the root's index for re-retrieval alone (Options.OpenRetrieve), opening it on first use.
func (c *Core) retriever(root string) (tools.Searcher, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, ErrClosed
	}
	c.rootActive[root] = c.now()
	m, ok := c.retrievers[root]
	if !ok {
		m = newManagedSearcher(c.ctx, root, c.opt.OpenRetrieve, c.now)
		c.retrievers[root] = m
	}
	c.mu.Unlock()
	if err := m.ensureOpen(); err != nil {
		return nil, err
	}
	return m, nil
}

// Halt cancels every running turn, each recording daemon.halted, and refuses new turns until Resume (DESIGN §6.6).
// Then it sweeps each session's sandbox for what its commands left running. A sweep that refuses kills nothing, and
// the session's log records daemon.halt_refused with the processes it listed.
func (c *Core) Halt(h proto.DaemonHalted) {
	c.mu.Lock()
	c.halted = &h
	ss := make([]*session, 0, len(c.sessions))
	for _, s := range c.sessions {
		ss = append(ss, s)
		s.mu.Lock()
		if s.cancel != nil {
			s.cancel(&halt.Halted{DaemonHalted: h})
		}
		s.mu.Unlock()
	}
	c.mu.Unlock()
	if c.opt.Sweep == nil {
		return
	}
	for _, s := range ss {
		r, err := c.opt.Sweep(s.target, false)
		if err != nil {
			r.Refused = "the sweep failed: " + err.Error()
		}
		if r.Refused == "" {
			continue
		}
		listed := r.Older
		if len(listed) == 0 {
			listed = r.Kill
		}
		ev := proto.DaemonHaltRefused{Reason: r.Refused}
		for _, p := range listed {
			ev.Processes = append(ev.Processes, proto.HaltProcess{PID: p.PID, Name: p.Name, Start: p.Start})
		}
		_ = s.recordAside(proto.EvDaemonHaltRefused, ev) // unrecorded while another process writes the log
	}
}

// recordAside appends an event to the session's log from outside a turn's own writes (Halt's daemon.halt_refused) and
// passes it on, after what another process wrote while the log was idle. While another process is writing the log
// the event goes unrecorded: appending would take the log back and swallow what that process wrote. A running turn
// keeps its log; an idle session's is given up again.
func (s *session) recordAside(typ proto.EventType, payload any) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.appendAside(typ, payload)
}

// appendAside is recordAside for a caller that holds wmu. It returns why the event went unrecorded, nil when it was.
func (s *session) appendAside(typ proto.EventType, payload any) error {
	foreign, err := s.log.Wake()
	if err != nil {
		return err
	}
	for _, ev := range foreign {
		s.emit(ev)
	}
	if haltHook != nil {
		haltHook()
	}
	if s.beforeAside != nil {
		err = s.beforeAside(typ)
	}
	if err == nil {
		var e proto.Event
		if e, err = s.log.Append(typ, 0, payload); err == nil {
			s.emit(e)
		}
	}
	s.mu.Lock() // the check and the idle together, as a turn's end does them
	if !s.running {
		_ = s.log.Idle() // the append took the lock back; a running turn keeps it
	}
	s.mu.Unlock()
	return err
}

// Resume lets new turns start again.
func (c *Core) Resume() {
	c.mu.Lock()
	c.halted = nil
	c.mu.Unlock()
}

// unregister drops a session's sweep target when the session is not created after all.
func (c *Core) unregister(id proto.SessionID) {
	if c.opt.HaltDir != "" {
		_ = halt.Unregister(c.opt.HaltDir, string(id))
	}
}

// workspaceChanged reports whether git sees any change in root, tracked or untracked, since its last commit: an edit
// task's done asks it (loop.Config.Changed).
func workspaceChanged(root string) (bool, error) {
	out, err := exec.Command("git", "-C", root, "status", "--porcelain", "--untracked-files=all").Output()
	if err != nil {
		return false, fmt.Errorf("git status: %w", err)
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

// multiSections is several loop.Sections as one: each call's texts in order, and every compaction told to all.
type multiSections []loop.Sections

func (m multiSections) ForCall(id, tool string, input json.RawMessage) string {
	var b strings.Builder
	for _, s := range m {
		b.WriteString(s.ForCall(id, tool, input))
	}
	return b.String()
}

func (m multiSections) Masked(ids []string) {
	for _, s := range m {
		s.Masked(ids)
	}
}

func (m multiSections) Drop(id string) {
	for _, s := range m {
		s.Drop(id)
	}
}

// readInstructions returns the first of instructionFiles at root, whole and labelled with its name, or "", and the scan's
// warning about it.
func readInstructions(root string) (text, notice string) {
	if name, content, note := readInstructionFileScanned(root); name != "" {
		return "Project instructions, from " + name + ":\n\n" + content, note
	}
	return "", ""
}

// readInstructionFile is the first of instructionFiles at root and its content, as the model is shown it (invisible
// characters escaped), or "".
func readInstructionFile(root string) (name, content string) {
	name, content, _ = readInstructionFileScanned(root)
	return name, content
}

// ReadInstructionFile reads the first workspace instruction file (AGENTS.md, CLAUDE.md or CONTEXT.md) at root, escapes
// invisible characters, and returns the scan notice when any were present (window.ScanPrompt). It returns empty strings
// when root has none.
func ReadInstructionFile(root string) (name, content, notice string) {
	return readInstructionFileScanned(root)
}

// readInstructionFileScanned is readInstructionFile with the scan's warning for the owner (window.ScanPrompt), "" when the
// file is clean. Every instruction file a session loads comes through here.
func readInstructionFileScanned(root string) (name, content, notice string) {
	for _, name := range instructionFiles {
		if b, err := os.ReadFile(filepath.Join(root, name)); err == nil {
			raw := string(b)
			return name, window.EscapeInvisible(raw), window.ScanNotice(name, window.ScanPrompt(raw))
		}
	}
	return "", "", ""
}

// currentSymbol is the index an auto-mode session's current-symbol note reads (Options.CurrentSymbol): symbols when the
// session has one, else the root's lazily opened OpenSpans index, else nil, which turns the note off.
func (c *Core) currentSymbol(root string, symbols tools.Symbols) tools.Symbols {
	switch {
	case !c.opt.CurrentSymbol:
		return nil
	case symbols != nil:
		return symbols
	case c.opt.OpenSpans == nil:
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rootActive[root] = c.now()
	l, ok := c.spans[root]
	if !ok {
		l = &lazySpans{root: root, open: c.opt.OpenSpans, now: c.now}
		c.spans[root] = l
	}
	return l
}

// verifyBuild is Options.VerifyBuild for root, "" without one.
func (c *Core) verifyBuild(root string) string {
	if c.opt.VerifyBuild == nil {
		return ""
	}
	return c.opt.VerifyBuild(root)
}

// configRefusal is the refusal of anything that would build a session with this core's options after the config file
// changed (Options.ConfigStale): session/new, a reopen and a fork. nil while the config is current, or with no check.
func (c *Core) configRefusal() *proto.Error {
	if c.opt.ConfigStale == nil {
		return nil
	}
	if why := c.opt.ConfigStale(); why != "" {
		return &proto.Error{Code: proto.CodeConfigChanged, Message: why}
	}
	return nil
}
