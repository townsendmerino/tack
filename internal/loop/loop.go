package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/townsendmerino/tack/internal/halt"
	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/shell"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/tools"
)

// Budget bounds each turn and the whole session (DESIGN §6.3). A trip ends the turn with budget.exceeded; a session
// budget, once tripped, ends every later turn before its first request. Every limit must be positive.
//
// Tokens are the ones the server computed: the prefilled share of the prompt plus the output, or the whole prompt
// plus the output when the server does not report reuse.
type Budget struct {
	MaxRequests  int
	MaxToolCalls int
	MaxWall      time.Duration
	MaxTokens    int // output tokens per request
	TurnTokens   int
	// MaxErrors caps tool calls in a row that end in an error or a denial; a call that succeeds resets the count.
	MaxErrors int
	// SessionTokens and SessionToolCalls count from when the loop is made.
	SessionTokens    int
	SessionToolCalls int
}

func (b Budget) check() error {
	for name, v := range map[string]int64{"MaxRequests": int64(b.MaxRequests), "MaxToolCalls": int64(b.MaxToolCalls),
		"MaxWall": int64(b.MaxWall), "MaxTokens": int64(b.MaxTokens), "TurnTokens": int64(b.TurnTokens),
		"MaxErrors": int64(b.MaxErrors), "SessionTokens": int64(b.SessionTokens), "SessionToolCalls": int64(b.SessionToolCalls)} {
		if v <= 0 {
			return fmt.Errorf("loop: budget %s is %d; every budget must be positive", name, v)
		}
	}
	return nil
}

// Sections is an instruction file read by section (window.Instructions): ForCall is the text call id brings in, ""
// for none; Masked says a compaction stubbed these calls' results; Drop takes back the note ForCall just gave id, when
// it did not fit the call's result.
type Sections interface {
	ForCall(id, tool string, input json.RawMessage) string
	Masked(ids []string)
	Drop(id string)
}

// Config is what a session's loop runs with.
type Config struct {
	Source models.Source
	Tools  *tools.Set
	WS     *tools.Workspace
	Log    *store.Log
	Blobs  *store.Blobs
	Budget Budget
	// TripwireLimit is how many counted shell calls hold the session (guard.go). It is the owner's setting, from his own config.toml and
	// never a repository's; 0 turns the guard off.
	TripwireLimit int
	// Sampling goes with every request (server.Conversation.Sampling).
	Sampling server.Sampling
	// Emit receives every event as it happens, persisted or live-only, after the log has it.
	Emit func(proto.Event)
	// Notices are warnings for the owner about what loaded into the first prompt (the prompt-text scan, DESIGN §6.6). Start
	// records each as an error event of class NoticeClass right after the session's first user message, once.
	Notices []string
	// Record, when set, brackets each event a turn records from Run, its append and its Emit together: it must call
	// record once and return its error. A caller with other writers to the log (core's Halt) holds its write lock across
	// both, so no event of theirs takes a higher seq and goes out first (core's session.recordTurn). The turn's last
	// record is its turn.end. Start's user.message is not bracketed: its caller holds that lock already. Nil records
	// plainly.
	Record func(typ proto.EventType, record func() error) error
	// MaxResultBytes caps a tool result the model sees; beyond it, head and tail are kept and the full output goes to
	// the blob store. Default 16 KiB.
	MaxResultBytes int
	// KeepErrorLines also keeps, in a cut result, the lines from the omitted middle that look like errors (errorlines.go).
	KeepErrorLines bool
	// FitWindow also caps each result at the room the window has left after the last request, less a reserve for the
	// next reply (fitRoom); a long result that meets less than fitMinBytes of room becomes a "window nearly full" note,
	// and every cut says how much it cut and how to narrow it. Off, results are capped by MaxResultBytes alone
	// (calibration pre-registration §4.6).
	FitWindow bool
	// FitReplyTokens is the reply FitWindow's reserve allows for, in max_tokens' place; 0 is max_tokens, the reserve
	// as it was before the setting (docs/measurements/e1-window-estimate-2026-11-30.md). It does not change max_tokens.
	FitReplyTokens int
	// CodeModeHint ends the system prompt with CodeModeHint when Tools has run_script (tools.Options.CodeMode); without
	// run_script it changes nothing. New checks it once, when it builds the system prompt.
	CodeModeHint bool
	// StopRepeats ends a turn with repeat_loop when one call repeats RepeatLimit times with an unchanged result
	// (RepeatGuard; calibration pre-registration §4.5).
	StopRepeats bool
	// Interp asks a supporting server for constrained tool-vote probabilities and attention-layer coverage on each request,
	// recorded in proto.Usage.Interp.
	Interp bool
	// BanFailedRepeat excludes failed or refused tool calls on the immediate retry, plus read-only calls that already
	// repeated with an unchanged result until a file changes (banrepeat.go).
	BanFailedRepeat bool
	// SalienceMask ranks non-superseded observation-masking candidates by full-attention salience density (salience / tokens)
	// reported by the server, stubbing the lowest-density half of candidate bytes first (mask.go).
	SalienceMask bool
	// BanRepeatTool excludes a repeated read-only or consecutively failing tool's name at token 1 for the next request,
	// ignoring [window nearly full] cliff notes (banrepeat.go).
	BanRepeatTool bool
	// DeathNotes adds to a bash result why the command died (deathnotes.go): that it stalled, or that it keeps failing
	// with no file changed.
	DeathNotes bool
	// StopCycles ends a turn with cycle_loop when a sequence of calls with period 2 to 4 has run CycleRounds times with
	// unchanged results (cycle.go).
	StopCycles bool
	// BudgetWarning tells the model once a turn that a per-turn budget is nearly used (budgetwarn.go).
	BudgetWarning bool
	// MaskObservations compacts the history once the last prompt reaches 75% of the served window: a read of a file
	// that a later read of the same version covers, and command output older than the last 3 requests, each become a
	// one-line stub, and a compaction event records what was replaced. The next compaction waits for the prompt to grow
	// 10% of the window (mask.go; calibration §15.2; DESIGN §7.6). Off, history is only appended to.
	MaskObservations bool
	// Summarize adds compaction's summarizing step (DESIGN §7.6; summarize.go, Session.summarize): when the last prompt
	// has reached 75% of the window and masking cannot bring it under, the oldest half of the turns before the last 3
	// requests become one summary message, written by the model's thinking-off alias. Off, no summary is made.
	Summarize bool
	// SummaryStatements has the summarizer answer with the lines to add, change or end, which code applies, in place of
	// writing the whole body again (statements.go; DESIGN §7.6). It needs Summarize.
	SummaryStatements bool
	// SummaryInContext writes the summary with one request that extends the conversation (SummarizeInContext), so the
	// server reuses the prefix it holds, when that request and its reply fit the window; otherwise, or when it fails,
	// the chunked summarizer writes it. Not with SummaryStatements. It needs Summarize.
	SummaryInContext bool
	// History says the session has the history tool (tools.Options.History): masked stubs then name it, with the
	// request number to give it, and a summary's header says the turns it replaced can be fetched with it. Off, the
	// stubs and the header are as they were, so a session without the tool is told of nothing it cannot call.
	History bool
	// SummaryRetrieve, when above 0, re-retrieves after each summary (summary_retrieve.go; DESIGN §7.6, step 3): its open
	// threads are searched through Searcher, and the hits, within SummaryRetrieve percent of the window, become the
	// summary message's last section. It needs Summarize and a Searcher; 0 is off.
	SummaryRetrieve int
	// Searcher is ken's, as the search tool has it; nil without ken.
	Searcher tools.Searcher
	// CompactAtCliff makes the loop react when stuck (mask.go; calibration §16.2):
	//   - at the turn's first FitWindow nearly-full note where something can be stubbed, it compacts before the next
	//     request: besides what MaskObservations stubs, grep and glob output and whole-file reads from before the last
	//     3 requests become one-line stubs;
	//   - when StopRepeats would end the turn on a call answered with that note, it compacts the same way and goes on,
	//     at most stuckMax times a turn.
	CompactAtCliff bool
	// WidenRepeats is progressive widening: a whole read or grep whose base-cap result was shown, and is asked for
	// again unchanged, is shown with 3 times its cap, then all of a file or 10 times a grep's cap (tools.WithWiden; shownChain). A result replaced by the
	// nearly-full note, or cut, was not shown whole and freezes the chain. Repeats are counted on what was shown. It is
	// separate from CompactAtCliff and not yet screened (calibration §16.2, Francis 2026-11-01 18:00).
	WidenRepeats bool
	// ReadLines is how many lines the session's read tool returns for a read with no range (tools.Options.WholeReadLines):
	// what masking takes such a read to cover. 0 means the default, 200.
	ReadLines int
	// ResultNotes appends a line saying what to do to an empty glob or grep result and to an unchanged repeat (notes.go;
	// calibration pre-registration §4.4).
	ResultNotes bool
	// VerifyDone refuses an edit task's done, up to VerifyRefusals times, until a verification has run since the latest
	// successful edit or write: a go build, vet or test, another toolchain's build or test, or one of VerifyCommands
	// (verify.go; calibration pre-registration §4.2).
	VerifyDone bool
	// Preflight, when set, runs once before the session's first turn sends anything: the workspace's build check in the
	// sandbox (preflight.go). Its result is a preflight event in the log and never enters the conversation; an outcome of
	// proto.PreflightEnvironment ends the turn StopEnvironment. nil runs none.
	Preflight func(context.Context) proto.Preflight
	// VerifyCommands are the workspace's own verification command lines, from the owner's config ([[verify]];
	// config.Verify): a bash call running one counts as a verification, and a refusal of done asks for the first. They are
	// parsed by Perms, as the calls are, and decide nothing about whether a call may run.
	VerifyCommands []string
	// FixTest, when not "", makes the turn a fix task's (tack fix): the named test's command line is done's check, in
	// place of VerifyDone's. After a change, done is refused until a bash call has run that test since (RunsTest), up to
	// VerifyRefusals times, and done's answer says whether its latest run passed (DoneFixPassed, DoneFixFailed,
	// DoneFixNotRun).
	FixTest string
	// RestateTask makes the refusal of a done with no change quote the turn's task back (DoneNoChangeRestated) instead of
	// DoneNoChange alone. It changes only that refusal's text: still once per turn, still ended by the second done.
	RestateTask bool
	// BuildAfterEdit builds the package of a .go file after each successful edit or write, in Shell, and appends the
	// errors to the result when it does not build (build.go). Shell is the session's shell, the one bash runs in; without
	// it, nothing is built.
	BuildAfterEdit bool
	Shell          tools.Shell
	// Perms decides every tool call that changes something, in Mode (DESIGN §6.6). Without it such a call is refused:
	// a session whose tools can write must have an engine. Approve asks the user when the engine asks; nil means no one
	// is attached, and a call that needs the user is refused.
	Perms   *perms.Engine
	Mode    proto.Mode
	Approve Approver
	// Snapshots, when set, takes a snapshot of the working tree before each bash call (DESIGN §6.8). What the snapshot can undo
	// then needs no question (perms.Engine.Snapshotted), and a checkpoint event records it or why there is none.
	Snapshots Snapshotter
	// EditTask makes every request require a tool call (tool_choice any) and ends a turn only through the done tool,
	// which Tools must hold. Changed reports whether the workspace differs from where the session began; done with
	// no change is refused once (DoneNoChange), R13's loop mitigation (DESIGN §17).
	EditTask bool
	Changed  func() (bool, error)
	// Sections loads the instruction file's sections a tool call brings in (DESIGN §2.3; window.Instructions): after a
	// call runs, what ForCall returns is added to its result, and a compaction that stubs results tells it with Masked.
	// nil loads none.
	Sections Sections
	// Now and Sleep are replaced by tests.
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error
}

// Session is one session's loop. Turns run one at a time; it is not safe for concurrent use, except Drain.
type Session struct {
	guard    guard       // the tripwire's count and hold (guard.go)
	pruned   bool        // Config.Snapshots has pruned its old checkpoints for this session
	draining atomic.Bool // Drain was called: the running turn stops between steps
	cfg      Config
	declared verifiers   // Config.VerifyCommands, resolved once by New
	steers   *SteerQueue // the current turn's steering, a fresh queue each Start (steer.go)
	conv     *server.Conversation
	requests int // requests sent in the session so far
	tokens   int // tokens the server computed in the session so far (Budget)
	calls    int // tool calls run in the session so far
	turns    int
	pending  string // text of the turn Start opened
	userSeq  int64
	// obs is every tool result the conversation holds, and lastPrompt the last response's prompt tokens: what
	// observation masking reads (Config.MaskObservations, mask.go).
	obs        []observation
	vers       fileVersions
	lastPrompt int
	// winPrompt is the last response's prompt tokens that the server reported (over 0), and winBytes its request's JSON
	// bytes: what overWindow estimates the next request from. Unlike lastPrompt, Resume restores them from the log.
	winPrompt, winBytes int
	// estPrompt and estBytes are the same mark for request.sent's display estimate (promptEstimate), kept whether or not
	// the window is known, so the estimate never moves the window's own state.
	estPrompt, estBytes int
	compacted           bool       // a compaction has run
	maskFloor           int        // the prompt of the first response after the last compaction; 0 until it arrives
	cliffNote           bool       // a result got fit_window's nearly-full note since the last request (Config.CompactAtCliff)
	cliffDone           bool       // a cliff compaction masked something this turn
	stuckDone           int        // stuck compactions this turn (stuckMax)
	shown               shownChain // this turn's progressive widening (Config.CompactAtCliff)
	// What summarizing reads (Config.Summarize, summarize_live.go): where the assistant messages are, the last seq a
	// summary covered and that summary's body; freed is what this request's masking freed, in bytes; sumFloor is the
	// prompt at the last summary attempt that changed nothing, 0 if none (summarizeDue backs off from it). It is not
	// rebuilt on resume: a resumed session's next request opens a new turn, which clears it.
	sumFloor     int
	cuts         summaryCuts
	summarizedTo int64
	body         string
	freed        int
	fast         string // the summarizing model (fastModel), once fastKnown
	fastKnown    bool
}

// New returns a session's loop.
func New(cfg Config) *Session {
	if cfg.MaxResultBytes == 0 {
		cfg.MaxResultBytes = 16 << 10
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	if cfg.Emit == nil {
		cfg.Emit = func(proto.Event) {}
	}
	conv := &server.Conversation{System: SystemPrompt, Tools: cfg.Tools.Specs(), MaxTokens: cfg.Budget.MaxTokens,
		Sampling: cfg.Sampling}
	if cfg.EditTask {
		conv.System, conv.ToolChoice = EditSystemPrompt, "any"
	}
	if cfg.CodeModeHint && has(cfg.Tools, tools.ScriptTool) {
		conv.System += "\n" + CodeModeHint
	}
	s := &Session{cfg: cfg, conv: conv, steers: &SteerQueue{}}
	if cfg.Perms != nil && len(cfg.VerifyCommands) > 0 {
		s.declared = resolveVerifiers(cfg.Perms, cfg.VerifyCommands)
		for _, l := range s.declared.unusable {
			s.cfg.Notices = append(s.cfg.Notices, fmt.Sprintf("The verification command %q, declared for this workspace in the "+
				"owner's config, names no program tack finds here, so it cannot count as a verification.", l))
		}
	}
	return s
}

// turnVerifiers is what counts as a verification this turn: the declared commands as New resolved them, and the
// workspace root for refusal advice.
func (s *Session) turnVerifiers() verifiers {
	v := s.declared
	if s.cfg.Perms != nil {
		v.root = s.cfg.Perms.Root
	}
	return v
}

// Conversation is the session's conversation so far, for tests and for checking it against a rebuild from the log.
func (s *Session) Conversation() *server.Conversation { return s.conv }

// record appends an event the turn makes and emits it, inside Config.Record's bracket when there is one.
func (s *Session) record(typ proto.EventType, cause int64, payload any) (proto.Event, error) {
	var ev proto.Event
	appendEmit := func() error {
		var err error
		ev, err = s.append(typ, cause, payload)
		return err
	}
	if s.cfg.Record == nil {
		return ev, appendEmit()
	}
	return ev, s.cfg.Record(typ, appendEmit)
}

// append appends an event and emits it, with no bracket.
func (s *Session) append(typ proto.EventType, cause int64, payload any) (proto.Event, error) {
	ev, err := s.cfg.Log.Append(typ, cause, payload)
	if err != nil {
		return ev, err
	}
	s.cfg.Emit(ev)
	return ev, nil
}

// SetMode changes the mode the session's permission engine decides in, from the next turn. The caller must not call it while a turn
// runs. It is only for a move that leaves the tool set as it is: among the modes that have the edit tools, never to or from plan.
func (s *Session) SetMode(m proto.Mode) { s.cfg.Mode = m }

// Start records the user's message and opens a turn; Run completes it. Splitting them lets the protocol answer
// session/prompt with the message's seq before the turn runs.
func (s *Session) Start(text string) (int64, error) {
	if s.Held() {
		return 0, ErrHeld
	}
	if s.pending != "" {
		return 0, errors.New("loop: a turn is already started")
	}
	ev, err := s.append(proto.EvUserMessage, 0, proto.UserMessage{Content: []proto.ContentBlock{proto.Text(text)}}) // unbracketed: Config.Record
	if err != nil {
		return 0, err
	}
	s.pending, s.userSeq = text, ev.Seq
	for _, n := range s.cfg.Notices {
		if _, err := s.append(proto.EvError, ev.Seq, proto.ErrorEvent{Class: NoticeClass, Message: n}); err != nil {
			return 0, err
		}
	}
	s.cfg.Notices = nil // once
	return ev.Seq, nil
}

// Turn is Start then Run.
func (s *Session) Turn(ctx context.Context, text string) (string, error) {
	if _, err := s.Start(text); err != nil {
		return proto.StopError, err
	}
	return s.Run(ctx)
}

// Run takes the started turn to its end and returns the stop reason it recorded in turn.end. The returned error is
// for failures to record; a model or tool failure is an event and a stop reason, not an error.
func (s *Session) Run(ctx context.Context) (string, error) {
	text := s.pending
	s.pending = ""
	cause := s.userSeq
	first := s.turns == 0
	s.turns++
	// turn.end is the turn's last act: once it is emitted the session may start the next turn (core's emitTurn), so
	// nothing of this one may write shared state after it. ended keeps the deferred snapshot reset off that path.
	ended := false
	end := func(reason string) (string, error) {
		if _, err := s.conv.CancelPending("the turn ended (" + reason + ")"); err != nil {
			return reason, err
		}
		_ = s.conv.EndTurn()
		s.endSnapshot()
		ended = true
		_, err := s.record(proto.EvTurnEnd, cause, proto.TurnEnd{StopReason: reason})
		return reason, err
	}
	fail := func(class string, err error) (string, error) {
		if _, rerr := s.record(proto.EvError, cause, proto.ErrorEvent{Class: class, Message: err.Error()}); rerr != nil {
			return proto.StopError, rerr
		}
		return end(proto.StopError)
	}
	trip := func(budget string, limit, value float64) (string, error) {
		if _, err := s.record(proto.EvBudgetExceeded, cause, proto.BudgetExceeded{Budget: budget, Limit: limit, Value: value}); err != nil {
			return proto.StopBudget, err
		}
		return end(proto.StopBudget)
	}

	// stopped ends a turn whose context was cancelled: by the user, or by tack's halt, which the log records first.
	stopped := func() (string, error) {
		if errors.Is(context.Cause(ctx), ErrHeld) { // held while a question waited (core counted a refused edit of a rule)
			return end(proto.StopHeld)
		}
		if errors.Is(context.Cause(ctx), ErrShutdown) {
			return end(proto.StopShutdown)
		}
		var h *halt.Halted
		if !errors.As(context.Cause(ctx), &h) {
			return end(proto.StopCancelled)
		}
		if _, err := s.record(proto.EvDaemonHalted, cause, h.DaemonHalted); err != nil {
			return proto.StopHalted, err
		}
		return end(proto.StopHalted)
	}

	if err := s.conv.BeginTurn(UserText(first, s.cfg.WS.Root(), text), false); err != nil {
		return fail("internal", err)
	}
	if ctx.Err() != nil { // halted or cancelled before the turn began
		return stopped()
	}
	env, err := s.preflight(ctx, first, cause)
	// budgetFrom is the wall budget's clock. It starts after preflight's check, which is never the model's time, and it
	// is the turn's only clock: the early ends above and below (an error, a cancel, environment) compute no duration,
	// and turn.end records none.
	budgetFrom := s.cfg.Now()
	switch {
	case err != nil:
		return fail("internal", err)
	case ctx.Err() != nil: // halted or cancelled while the check ran: a cancel, whatever the check made of it
		return stopped()
	case env:
		return end(proto.StopEnvironment)
	}
	bud := s.cfg.Budget
	if err := bud.check(); err != nil {
		return fail("internal", err)
	}
	srv, err := s.cfg.Source.Ensure(ctx)
	if err != nil {
		if ctx.Err() != nil { // halted or cancelled while the server was starting: not the server's fault
			return stopped()
		}
		return fail("server", err)
	}
	s.conv.Model = s.cfg.Source.Model()

	requests, calls, tokens, errorsInARow := 0, 0, 0, 0
	doneRefused, finished := false, false                   // an edit task's done (Config.EditTask)
	lastFailed := "\x00"                                    // the last call's key when it failed (callKey); no call has that key
	resent := 0                                             // resends of this request after a refusal for no tool call (NoToolCallNudge)
	var room *int                                           // bytes this response's results may still take (Config.FitWindow); nil: no window cap
	var repeats RepeatGuard                                 // the turn's unchanged repeats (Config.StopRepeats)
	var banRepeats banRepeatState                           // per-turn grammar exclusions (Config.BanFailedRepeat)
	var banTools banRepeatToolState                         // per-turn tool-name grammar nudges (Config.BanRepeatTool)
	deaths := deathNotes{ws: s.cfg.WS}                      // the turn's failed commands (Config.DeathNotes)
	var cycles cycleGuard                                   // the turn's recent calls (Config.StopCycles)
	cycled, warned := false, false                          // a cycle completed; the budget warning went out (BudgetWarning)
	var stopKeys []string                                   // this response's calls that reached RepeatLimit answered with the nearly-full note
	stopAway := false                                       // a call of this response reached RepeatLimit away from the cliff
	s.cliffNote, s.cliffDone, s.stuckDone = false, false, 0 // Config.CompactAtCliff's per-turn arming
	s.sumFloor = 0                                          // a new turn may summarize again (summarizeDue)
	s.shown = shownChain{}                                  // and its widening
	// The turn's changes and verifications (Config.VerifyDone, FixTest).
	verify := verifyState{counted: s.turnVerifiers(), fix: s.cfg.FixTest}
	// The snapshot reset on every other way out, an error's too.
	defer func() {
		if !ended {
			s.endSnapshot()
		}
	}()
	verify.tests = newTestChanges(text, s.cfg.WS)
	repeatLoop := false
	for {
		if s.draining.Load() {
			return end(proto.StopShutdown)
		}
		switch el := s.cfg.Now().Sub(budgetFrom); {
		case requests >= bud.MaxRequests:
			return trip("requests", float64(bud.MaxRequests), float64(requests))
		case el >= bud.MaxWall:
			return trip("wall_ms", float64(bud.MaxWall.Milliseconds()), float64(el.Milliseconds()))
		case tokens >= bud.TurnTokens:
			return trip("tokens", float64(bud.TurnTokens), float64(tokens))
		case s.tokens >= bud.SessionTokens:
			return trip("session_tokens", float64(bud.SessionTokens), float64(s.tokens))
		case s.calls >= bud.SessionToolCalls:
			return trip("session_tool_calls", float64(bud.SessionToolCalls), float64(s.calls))
		}
		requests++
		s.requests++
		n := s.requests
		summarize := s.cfg.Summarize && s.due(s.cfg.Source.Window()) // read before masking moves the floor
		s.freed = 0
		if s.cfg.MaskObservations || s.cfg.CompactAtCliff {
			if err := s.compact(n, cause); err != nil {
				return proto.StopError, err
			}
		}
		if summarize {
			spent, err := s.summarizeDue(ctx, srv, n, cause)
			tokens += spent
			if err != nil {
				return proto.StopError, err
			}
			if ctx.Err() != nil { // halted or cancelled during the summarizer's call: no request goes out
				return stopped()
			}
		}
		// sentBytes is the request's JSON size, for request.sent's estimate (display only); reqBytes is the same when the
		// window is known and 0 otherwise, as the window's rate (fitRoom) and its check (overWindow) take it.
		// Steering joins the tool answer here, before the request's size is taken and checked against the window, so a
		// long steer counts as the bytes it adds. It is recorded as user.steer only once the request is certain to go out;
		// a request that is not sent takes it back, and a step that ends the turn leaves it undelivered (DESIGN §6.3).
		steers, err := s.joinSteers()
		if err != nil {
			return fail("internal", err)
		}
		// The budget warning follows the steering, and is sent and taken back as it is.
		var warning *proto.BudgetWarning
		if s.cfg.BudgetWarning && !warned && s.conv.EndsWithAnswer() {
			if w, ok := nearBudget(bud, requests-1, calls, tokens, s.cfg.Now().Sub(budgetFrom), s.cfg.EditTask); ok {
				if err := s.conv.AddToAnswer(w.Text); err != nil {
					return fail("internal", err)
				}
				warning = &w
			}
		}
		sentBytes, reqBytes := 0, 0
		if b, err := json.Marshal(s.conv.Request()); err == nil {
			sentBytes = len(b)
		}
		if w := s.cfg.Source.Window(); w > 0 {
			reqBytes = sentBytes
			over := s.overWindow(ctx, srv, w, reqBytes)
			if over || ctx.Err() != nil { // not sent: the session does not count the request
				s.requests--
				if warning != nil {
					if err := s.conv.DropFromAnswer(1); err != nil {
						return fail("internal", err)
					}
				}
				if err := s.takeBackSteers(steers); err != nil {
					return fail("internal", err)
				}
				if !over { // halted or cancelled during the count
					return stopped()
				}
				return end(proto.StopWindowFull) // the server would refuse it as too long
			}
		}
		if err := s.recordSteers(steers, cause); err != nil {
			return fail("internal", err)
		}
		if warning != nil {
			warned = true
			if _, err := s.record(proto.EvBudgetWarning, cause, *warning); err != nil {
				return fail("internal", err)
			}
		}
		// The one request this step sends: the size recorded in request.sent is measured on it, and Stream is given it, so the
		// number is the size of what is sent and not of a second copy.
		sendReq := s.conv.Request()
		if s.cfg.Log != nil {
			sendReq.RequestID = formatRequestID(string(s.cfg.Log.ID()), n)
		}
		if s.cfg.Interp {
			sendReq.Interp = true
		}
		if s.wantSalience(n) {
			sendReq.InterpSalience = true
		}
		if s.cfg.BanFailedRepeat {
			sendReq.ExcludeCalls = banRepeats.active()
		}
		if s.cfg.BanRepeatTool {
			sendReq.ExcludeTools = banTools.active()
		}
		reqEv, err := s.record(proto.EvRequestSent, cause, proto.RequestSent{Request: n, Server: srv.Name(), Model: s.conv.Model,
			Prompt: s.promptEstimate(sentBytes), Bytes: wireBytes(srv, sendReq)})
		if err != nil {
			return proto.StopError, err
		}
		resp, err := s.stream(ctx, srv, sendReq, reqEv.Seq)
		if err == nil && ctx.Err() != nil {
			// Cancelled while the response was on its way and it arrived whole anyway (the client returned it as the
			// cancel landed): the user asked to stop, so the turn ends cancelled, not with a reply that would read as
			// a normal end and start a queued follow-up.
			err = ctx.Err()
		}
		if err != nil {
			if ctx.Err() != nil {
				return stopped()
			}
			if se := (*server.Error)(nil); errors.As(err, &se) && se.NoToolCall() && resent < MaxNoToolCallResends {
				resent++
				if _, err := s.record(proto.EvError, reqEv.Seq, proto.ErrorEvent{Class: NoToolCallClass, Message: se.Error(), Retrying: true}); err != nil {
					return proto.StopError, err
				}
				if err := s.conv.Nudge(NoToolCallNudge); err != nil {
					return fail("internal", err)
				}
				continue
			}
			return fail("server", err)
		}
		resent = 0
		s.cfg.Source.Touch()
		msgEv, err := s.record(proto.EvAssistantMessage, reqEv.Seq, proto.AssistantMessage{Request: n, Content: resp.Content, StopReason: resp.StopReason})
		if err != nil {
			return proto.StopError, err
		}
		u := usageOf(n, srv.Name(), resp)
		if s.cfg.SalienceMask {
			s.noteSalience(u.Interp)
		}
		s.noteUsage(u.Prompt)
		if u.Prompt > 0 && reqBytes > 0 {
			s.winPrompt, s.winBytes = u.Prompt, reqBytes
		}
		if u.Prompt > 0 && sentBytes > 0 {
			s.estPrompt, s.estBytes = u.Prompt, sentBytes
		}
		if _, err := s.record(proto.EvUsage, reqEv.Seq, u); err != nil {
			return proto.StopError, err
		}
		computed := computedTokens(u)
		tokens += computed
		s.tokens += computed
		room = nil
		if s.cfg.FitWindow {
			if r, ok := s.fitRoom(u, reqBytes); ok {
				room = &r
			}
		}
		s.cuts.add(msgEv.Seq, len(s.conv.Messages()))
		if err := s.conv.AddResponse(resp.Content); err != nil {
			return fail("internal", err)
		}
		if len(s.conv.Pending()) == 0 {
			if resp.StopReason == "max_tokens" {
				// A reply stopped short of its own limit was stopped by the window: the prompt left no room.
				if s.conv.MaxTokens > 0 && resp.Usage.OutputTokens < s.conv.MaxTokens {
					return end(proto.StopWindowFull)
				}
				return end(proto.StopMaxTokens)
			}
			return end(proto.StopEndTurn)
		}

		var results []server.ToolResult
		var over *proto.BudgetExceeded // the tool-call budget a call in this response tripped
		if s.cfg.BanFailedRepeat {
			banRepeats.beginResponse()
		}
		if s.cfg.BanRepeatTool {
			banTools.beginResponse()
		}
		for _, b := range resp.Content {
			if b.Type != "tool_use" {
				continue
			}
			callEv, err := s.record(proto.EvToolCall, msgEv.Seq, proto.ToolCall{ID: b.ID, Name: b.Name, Input: b.Input})
			if err != nil {
				return proto.StopError, err
			}
			var fin proto.ToolFinished
			var ran tools.Result // what the tool itself returned, when it ran: its Empty and State
			ranTool := false     // the tool ran to an outcome, ok or error: it was not refused, cancelled or over a budget
			level := 0           // the call's widening (tools.WithWiden), 0 for none
			tree := ""           // the workspace before a command that has failed already (deathNotes.before)
			key := callKey(b)
			switch {
			case resp.Malformed[b.ID] != "":
				fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeError, Result: "error: malformed tool call: " + resp.Malformed[b.ID]}
			case key == lastFailed:
				fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeError, Result: RepeatedCall}
			case ctx.Err() != nil:
				fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeCancelled, Result: "error: not run: " + notRun(ctx)}
			case s.draining.Load():
				fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeCancelled, Result: "error: not run: " + ErrShutdown.Error()}
			case calls >= bud.MaxToolCalls:
				over = &proto.BudgetExceeded{Budget: "tool_calls", Limit: float64(bud.MaxToolCalls), Value: float64(calls + 1)}
				fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeCancelled,
					Result: fmt.Sprintf("error: not run: the turn's tool-call budget (%d) was exceeded", bud.MaxToolCalls)}
			case s.calls >= bud.SessionToolCalls:
				over = &proto.BudgetExceeded{Budget: "session_tool_calls", Limit: float64(bud.SessionToolCalls), Value: float64(s.calls + 1)}
				fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeCancelled,
					Result: fmt.Sprintf("error: not run: the session's tool-call budget (%d) was exceeded", bud.SessionToolCalls)}
			case b.Name == "done" && s.cfg.EditTask:
				calls++
				s.calls++
				// An unreadable workspace counts as changed: the refusal is for a model that has not tried, and a
				// failure to tell must not keep one that has from finishing.
				changed := true
				if s.cfg.Changed != nil {
					if c, err := s.cfg.Changed(); err == nil {
						changed = c
					}
				}
				if !changed && !doneRefused {
					doneRefused = true
					fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeOK, Result: DoneNoChange}
					if s.cfg.RestateTask {
						fin.Result = DoneNoChangeRestated(text)
					}
				} else if verify.refuses(s.cfg.VerifyDone) {
					// ok, like DoneNoChange, so an identical done after it runs and counts instead of being answered
					// RepeatedCall.
					verify.refusals++
					fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeOK, Result: verify.refusal()}
				} else {
					finished = true
					fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeOK, Result: "done"}
					switch {
					case verify.fix != "":
						fin.Result = verify.fixFinish()
					case s.cfg.VerifyDone:
						fin.Result = verify.finish()
					}
					fin.Result += verify.tests.report(verify.last, verify.change)
				}
			default:
				if s.Held() { // the guard held the session on an earlier call of this response: nothing after it runs
					fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeDenied, Result: refusalText}
					break
				}
				calls++
				s.calls++
				checkpoint := s.takeSnapshot(ctx, b)
				var asked []string // what the question is about to hold, read before it: the reasons read the tree, which can change
				if checkpoint != nil {
					asked = s.cfg.Perms.ReasonsIn(bashCommand(b))
				}
				refused, by, err := s.permit(ctx, b, callEv.Seq)
				if checkpoint != nil {
					// Files can change while a question waits, so the snapshot is taken again after each one. If there's a reason now
					// that the question didn't hold, the yes was to something else: ask the whole of it, until an answer holds.
					for err == nil && refused == nil && by == proto.DecidedByUser {
						checkpoint = s.takeSnapshot(ctx, b)
						now := s.cfg.Perms.ReasonsIn(bashCommand(b))
						if subset(now, asked) {
							break
						}
						asked = now
						refused, by, err = s.permit(ctx, b, callEv.Seq)
					}
				}
				if err != nil {
					return proto.StopError, err
				}
				if refused != nil {
					fin = *refused
					s.endSnapshot()
					break
				}
				if checkpoint != nil {
					if _, err := s.record(proto.EvCheckpoint, callEv.Seq, *checkpoint); err != nil {
						return proto.StopError, err
					}
				}
				imaged, err := s.preImage(b)
				if err != nil {
					return proto.StopError, err
				}
				if imaged != nil {
					if _, err := s.record(proto.EvCheckpoint, callEv.Seq, *imaged); err != nil {
						return proto.StopError, err
					}
				}
				var full []byte
				// Progressive widening (Config.WidenRepeats; mask.go, shownChain): a whole read or a grep whose result
				// at the base cap was shown, and is asked for again, runs once at a wider cap; the tool also returns its
				// base-cap view (Base). If that differs from what was last shown, the output changed, and the base view
				// is shown instead.
				var pick func(*tools.Result)
				widenable := s.cfg.WidenRepeats && tools.Widenable(b.Name, b.Input)
				if widenable {
					if level = s.shown.level(key); level > 0 {
						pick = func(r *tools.Result) {
							base := r.Base
							if base == "" { // nothing to widen: no matches, an emptied file, an error
								base = r.Text
							}
							if !s.shown.same(key, base) { // the output changed: show it at the base cap
								if r.Base != "" {
									r.Text = r.Base
								}
								level = 0
							}
						}
					}
				}
				rem := Remaining{Tokens: min(bud.TurnTokens-tokens, bud.SessionTokens-s.tokens),
					ToolCalls: min(bud.MaxToolCalls-calls, bud.SessionToolCalls-s.calls)} // after this call: what a task's child may take
				tctx := withRemaining(tools.WithWiden(shell.WithApproval(ctx, by), level), rem)
				var inner *innerCalls
				if b.Name == tools.ScriptTool {
					inner = &innerCalls{s: s, turn: &calls, bud: bud}
					tctx = tools.WithInnerCall(tctx, inner.call)
				}
				if s.cfg.DeathNotes && b.Name == "bash" {
					tree = deaths.before(bashCommand(b))
				}
				if fin, full, ran, err = s.runTool(tctx, b, callEv.Seq, room, pick); err != nil {
					return proto.StopError, err
				}
				if imaged != nil {
					fin.After = s.afterImage(b)
				}
				tokens += fin.Tokens // a task's child: it counts toward this turn's and this session's budgets
				s.tokens += fin.Tokens
				if inner != nil { // a script's calls were charged as they ran (innerCalls.call)
					fin.Redacted = mergeKinds(fin.Redacted, inner.kinds)
				} else {
					calls += fin.Calls
					s.calls += fin.Calls
				}
				ranTool = fin.Outcome == proto.OutcomeOK || fin.Outcome == proto.OutcomeError
				if widenable {
					// The chain steps on the base-cap view. A note or a cut (ToolFinished.Truncated) was not shown whole: it
					// freezes the chain, and the widened lines are not recorded as shown.
					base := ran.Text
					if ran.Base != "" {
						base = ran.Base
					}
					s.shown.record(key, base, level, !fin.Truncated)
					if fin.Truncated {
						level = 0 // for coverage: a widened result not shown whole covers no more than the base
					}
					if level > 0 && ran.ShowWide != nil {
						ran.ShowWide() // the widened lines were shown: the workspace records them
					}
				}
				s.endSnapshot()
				verify.observe(calls, b.Name, b.Input, ran, s.cfg.Perms)
				// ADR-004's ordering rule: the blob, directory entry included, is durable before the event naming it is
				// recorded, so it is durable before any sync that makes that event durable.
				if full != nil {
					if _, err := s.cfg.Blobs.Put(full); err != nil {
						return proto.StopError, err
					}
				}
			}
			// The cycle rule reads the result the repeat rule reads, before any note.
			if s.cfg.StopCycles {
				if changedAFile(b.Name, ran) {
					cycles.reset()
					cycled = false // a later call of the same response can undo the cycle
				} else if cycles.observe(key, RepeatResult(fin.Result, ran.State)) > 0 {
					cycled = true
				}
			}
			// The repeat count is taken on the result before any note, so a note's own count cannot make a repeat
			// look changed; a replay recovers that result with StripNotes.
			if s.cfg.BanFailedRepeat {
				banRepeats.observe(b.Name, b.Input, fin, ran, s.readOnly(b.Name), b.Name == "done" && s.cfg.EditTask && !finished)
			}
			if s.cfg.BanRepeatTool {
				banTools.observe(b.Name, b.Input, fin, ran, s.readOnly(b.Name))
			}
			if s.cfg.StopRepeats || s.cfg.ResultNotes {
				n, stop := repeats.Observe(key, RepeatResult(fin.Result, ran.State))
				repeatLoop = repeatLoop || (s.cfg.StopRepeats && stop)
				if s.cfg.StopRepeats && stop {
					if strings.HasPrefix(fin.Result, nearlyFullOpen) {
						stopKeys = append(stopKeys, key)
					} else {
						stopAway = true
					}
				}
				if s.cfg.ResultNotes {
					fin.Result += resultNotes(b.Name, ran.Empty, n, s.cfg.StopRepeats)
				}
			}
			// Why a command died follows its output, after the repeat rule has compared the result.
			if s.cfg.DeathNotes && ranTool && b.Name == "bash" {
				fin.Result += deaths.after(bashCommand(b), tree, ran)
			}
			if s.cfg.BuildAfterEdit && fin.Outcome == proto.OutcomeOK && !ran.IsError && (b.Name == "edit" || b.Name == "write") {
				fin.Result += s.buildNote(ctx, b.Input)
			}
			// The instruction sections a call that ran brings in (Config.Sections) follow its own result, where the room
			// fit_window leaves allows; where it does not, they are not counted as in.
			if ranTool && s.cfg.Sections != nil {
				if note := s.cfg.Sections.ForCall(b.ID, b.Name, b.Input); note != "" {
					if room == nil || len(fin.Result)+len(note) <= *room {
						fin.Result += note
					} else {
						s.cfg.Sections.Drop(b.ID)
					}
				}
			}
			// edit's current-symbol note (tools.Options.CurrentSymbol) goes last, after the repeat count, and only where it
			// fits in the room fit_window leaves with the result.
			if ran.Note != "" && (room == nil || len(fin.Result)+len(ran.Note) <= *room) {
				fin.Result += ran.Note
			}
			if _, err := s.record(proto.EvToolFinished, callEv.Seq, fin); err != nil {
				return proto.StopError, err
			}
			results = append(results, server.ToolResult{ID: fin.ID, Result: fin.Result, IsError: fin.Outcome != proto.OutcomeOK})
			if s.cfg.MaskObservations || s.cfg.CompactAtCliff {
				o := observe(fin.ID, b.Name, b.Input, n, fin.Result, fin.Outcome == proto.OutcomeOK)
				o.callKey = key // a compaction that stubs it clears its widening chain
				s.track(o, fin.Truncated, level)
			}
			if room != nil {
				*room = max(0, *room-len(fin.Result))
			}
			switch fin.Outcome {
			case proto.OutcomeOK:
				errorsInARow, lastFailed = 0, ""
			case proto.OutcomeError, proto.OutcomeDenied:
				errorsInARow, lastFailed = errorsInARow+1, key
			default:
				lastFailed = ""
			}
		}
		if err := s.conv.AnswerTools(results); err != nil {
			return fail("internal", err)
		}
		if finished {
			return end(proto.StopDone)
		}
		if s.Held() { // the guard held the session on one of this response's calls: the turn ends here
			return end(proto.StopHeld)
		}
		if over != nil {
			return trip(over.Budget, over.Limit, over.Value)
		}
		// React when stuck (Config.CompactAtCliff): a repeat loop answered with the nearly-full note compacts and the turn
		// goes on. Every call of the response that reached the limit must be at the cliff; one away from it ends the
		// turn as before. The turn's first cliff compaction goes first, if it has not run; otherwise a stuck one, at
		// most stuckMax a turn. With neither, or nothing left to stub, the turn ends as before.
		if repeatLoop && s.cfg.CompactAtCliff && !stopAway && len(stopKeys) > 0 {
			m := 0
			if s.cliffNote && !s.cliffDone {
				var err error
				if m, err = s.compactNow(s.requests+1, cause, "cliff"); err != nil {
					return proto.StopError, err
				}
				s.cliffNote, s.cliffDone = false, m > 0
			}
			if m == 0 && s.stuckDone < stuckMax {
				var err error
				if m, err = s.compactNow(s.requests+1, cause, "stuck"); err != nil {
					return proto.StopError, err
				}
				if m > 0 {
					s.stuckDone++
				}
			}
			if m > 0 {
				for _, k := range stopKeys {
					repeats.Reset(k)
				}
				repeatLoop = false
			}
		}
		stopKeys, stopAway = nil, false
		if repeatLoop {
			return end(proto.StopRepeatLoop)
		}
		if cycled {
			return end(proto.StopCycleLoop)
		}
		if errorsInARow >= bud.MaxErrors {
			return trip("consecutive_errors", float64(bud.MaxErrors), float64(errorsInARow))
		}
		if ctx.Err() != nil {
			return stopped()
		}
	}
}

// Approver asks the user about a tool call the permission engine would not allow alone.
type Approver interface {
	Approve(ctx context.Context, req proto.PermissionRequested) (Approval, error)
}

// Approval is the user's answer. Session extends an allow to the rest of the session: for a shell command, each simple
// command it held becomes a rule (its program and first argument); for another tool, the tool itself.
type Approval struct {
	Allow   bool
	Session bool
	// Note is the user's words on a deny: they reach the model in the refused result, and PermissionResolved.Note.
	Note string
	// Rule is an edited rule the user wrote in place of the ones Session would add (with Allow and Session): the call is allowed and
	// only this rule is added. permit holds it to a narrowing of the rules from its own parse of the call (perms.Narrowing); one that
	// is not denies the call and adds nothing, whatever reached here.
	Rule string
}

// permit decides a call that changes something, records the decision, and returns the call's refused result when it
// may not run, or nil and who allowed it (perms.ByUser, ByRule or ByMode) when it may. A read-only tool needs no
// decision and records none.
func (s *Session) permit(ctx context.Context, b proto.ModelBlock, callSeq int64) (*proto.ToolFinished, string, error) {
	t, ok := s.cfg.Tools.Get(b.Name)
	if !ok || t.ReadOnly() {
		return nil, "", nil
	}
	resolve := func(r proto.PermissionResolved) (*proto.ToolFinished, string, error) {
		r.ID = b.ID
		if _, err := s.record(proto.EvPermissionResolved, callSeq, r); err != nil {
			return nil, "", err
		}
		if r.Decision == proto.DecisionAllow {
			return nil, r.By, nil
		}
		text := "error: not run: " + strings.Join(r.Reasons, "; ")
		if r.By == proto.DecidedByNoUser {
			text = "error: not run: it needs the user's approval, and no one is attached to answer (" +
				strings.Join(r.Reasons, "; ") + "). Find a way that needs no approval, or say what you would run and why."
		}
		return &proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeDenied, Result: text}, "", nil
	}
	if b.Name == "bash" && s.cfg.TripwireLimit > 0 && s.cfg.Perms != nil {
		if cmd := bashCommand(b); len(s.cfg.Perms.Tripwire(cmd)) > 0 {
			fin, err := s.tripwire(b, callSeq, cmd)
			return fin, "", err
		}
	}
	if s.cfg.Perms == nil {
		return resolve(proto.PermissionResolved{Decision: proto.DecisionDeny, By: proto.DecidedByMode,
			Reasons: []string{"this session has no permission engine, so nothing that changes files or runs commands may run"}})
	}
	v := s.cfg.Perms.Decide(s.cfg.Mode, b.Name, false, b.Input)
	switch v.Action {
	case perms.Allow:
		return resolve(proto.PermissionResolved{Decision: proto.DecisionAllow, By: v.By})
	case perms.Deny:
		return resolve(proto.PermissionResolved{Decision: proto.DecisionDeny, By: v.By, Reasons: v.Reasons})
	}
	req := proto.PermissionRequested{ID: b.ID, Tool: b.Name, Mode: s.cfg.Mode, Reasons: v.Reasons}
	if b.Name == "bash" {
		var in struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(b.Input, &in)
		req.Command = in.Command
		for _, c := range v.Parsed {
			req.Parsed = append(req.Parsed, c.String())
		}
		for _, r := range perms.SessionRules(b.Name, v.Parsed) {
			req.Rules = append(req.Rules, r.String()) // what the user may edit, from the daemon's own parse
		}
	}
	if _, err := s.record(proto.EvPermissionRequested, callSeq, req); err != nil {
		return nil, "", err
	}
	if s.cfg.Approve == nil {
		return resolve(proto.PermissionResolved{Decision: proto.DecisionDeny, By: proto.DecidedByNoUser, Reasons: v.Reasons})
	}
	a, err := s.cfg.Approve.Approve(ctx, req)
	if err != nil {
		by, why := proto.DecidedByNoUser, "the question was not answered: "+err.Error()
		if cause := context.Cause(ctx); errors.Is(cause, ErrUserCancel) {
			by, why = proto.DecidedByUser, "cancelled" // the user ended the turn with the question open
		} else if errors.As(cause, new(*halt.Halted)) || errors.Is(cause, ErrShutdown) {
			by, why = proto.DecidedByHalted, "the question ended unanswered: "+cause.Error() // not a user, nor the lack of one
		}
		return resolve(proto.PermissionResolved{Decision: proto.DecisionDeny, By: by, Reasons: append(v.Reasons, why)})
	}
	if !a.Allow {
		why := "the user declined"
		if a.Note != "" {
			why += ": " + a.Note
		}
		return resolve(proto.PermissionResolved{Decision: proto.DecisionDeny, By: proto.DecidedByUser, Scope: "once",
			Reasons: []string{why}, Note: a.Note})
	}
	r := proto.PermissionResolved{Decision: proto.DecisionAllow, By: proto.DecidedByUser, Scope: "once"}
	if a.Rule != "" {
		// Checked here against the call's own parse, not against what the client was shown: nothing a client sent is the baseline.
		rule, err := perms.Narrowing(perms.SessionRules(b.Name, v.Parsed), a.Rule)
		if err != nil || !a.Session {
			why := "the edited rule was refused, so nothing was allowed"
			if err != nil {
				why += ": " + err.Error()
			}
			return resolve(proto.PermissionResolved{Decision: proto.DecisionDeny, By: proto.DecidedByUser, Scope: "once", Reasons: []string{why}})
		}
		s.cfg.Perms.AddRule(rule)
		r.Scope, r.RuleAdded = "session", rule.String()
		return resolve(r)
	}
	if a.Session {
		r.Scope, r.RuleAdded = "session", strings.Join(s.cfg.Perms.AllowForSession(b.Name, v.Parsed), "; ")
	}
	return resolve(r)
}

// runTool records tool.started (fsynced by the store, so a crash leaves the call marked started), runs the tool and
// returns its tool.finished payload. When the output is too long for the model, the payload names a blob by handle
// and full holds the bytes; the caller stores them before recording the payload (ADR-004). room, when not nil, is the
// bytes the window has left for this response's results (Config.FitWindow). r is what the tool returned, redacted and escaped, for its
// Empty and State.
func (s *Session) runTool(ctx context.Context, b proto.ModelBlock, callSeq int64, room *int, pick func(*tools.Result)) (fin proto.ToolFinished, full []byte, r tools.Result, err error) {
	t, ok := s.cfg.Tools.Get(b.Name)
	if !ok { // checked by the client already; kept so a server that skipped the check cannot reach a nil tool
		return proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeError, Result: "error: no tool named " + b.Name}, nil, tools.Result{}, nil
	}
	if _, err := s.record(proto.EvToolStarted, callSeq, proto.ToolStarted{ID: b.ID}); err != nil {
		return proto.ToolFinished{}, nil, tools.Result{}, err
	}
	startedAt := time.Now()
	r, rerr := t.Run(context.WithValue(context.WithValue(ctx, callIDKey{}, b.ID), callSeqKey{}, callSeq), s.cfg.WS, b.Input)
	runMS := int(time.Since(startedAt).Milliseconds())
	if rerr != nil {
		r = tools.Result{Text: "error: " + rerr.Error(), IsError: true, Tokens: r.Tokens, Calls: r.Calls} // a cancelled task still spent them
	}
	// Redaction comes first, so neither the model, the log nor the blob store ever holds a credential it caught.
	var kinds []string
	r.Text, kinds = perms.Redact(r.Text)
	if r.Base != "" {
		var bk []string
		r.Base, bk = perms.Redact(r.Base)
		for _, k := range bk {
			if !slices.Contains(kinds, k) {
				kinds = append(kinds, k)
			}
		}
	}
	if r.Outputs != "" {
		var ok []string
		r.Outputs, ok = perms.Redact(r.Outputs)
		for _, k := range ok {
			if !slices.Contains(kinds, k) {
				kinds = append(kinds, k)
			}
		}
	}
	// Then the control characters, before anything measures, compares, cuts or stores the text.
	r.Text, r.Base, r.Note = escapeControl(r.Text), escapeControl(r.Base), escapeControl(r.Note)
	// A script's inner outputs (run_script) go to the blob store, durable before the call is recorded. The note naming them
	// is added after any cut, its length reserved from the cut, so a cut never drops the handle and the result stays
	// within the cap and fit_window's room.
	note, short, stored := "", "", "" // short is the note without its prose: what is kept when the note itself is too long
	if r.Outputs != "" && s.cfg.Blobs != nil {
		if h, err := s.cfg.Blobs.Put([]byte(escapeControl(r.Outputs))); err == nil {
			if _, ok := s.cfg.Tools.Get("read_output"); ok {
				stored = h
				note = fmt.Sprintf("\n\n[tack: the script made %d calls; read_output with handle %q pages their whole outputs]", r.Calls, h)
				short = fmt.Sprintf("\n\n[tack: outputs: read_output %q]", h)
			} else {
				note = fmt.Sprintf("\n\n[tack: the script made %d calls]", r.Calls)
				short = fmt.Sprintf("\n\n[tack: %d calls]", r.Calls)
			}
		} else {
			// A store that fails loses the outputs, not the session: the call's own result stands. The model is told only
			// that they were not stored; the store's error, which names its path, goes to the log.
			note = fmt.Sprintf("\n\n[tack: the script made %d calls; their outputs could not be stored]", r.Calls)
			short = "\n\n[tack: outputs not stored]"
			if _, rerr := s.record(proto.EvError, callSeq, proto.ErrorEvent{Class: proto.ErrorClassStore,
				Message: "run_script's outputs were not stored: " + err.Error()}); rerr != nil {
				return proto.ToolFinished{}, nil, tools.Result{}, rerr
			}
		}
	}
	// The note never takes more than half the cap, or of fit_window's room when that is smaller, so what the script printed
	// keeps at least the other half. It is never cut inside: its prose goes first, keeping the handle whole, and then the
	// whole note, which is logged, since the stored outputs are then named nowhere the model sees. (MaxResultBytes is
	// never 0 here: New makes 0 its default.)
	limit := s.cfg.MaxResultBytes
	if room != nil {
		limit = min(limit, *room)
	}
	if half := limit / 2; len(note) > half {
		note = short
		if len(note) > half {
			note = ""
			if stored != "" {
				if _, err := s.record(proto.EvError, callSeq, proto.ErrorEvent{Class: proto.ErrorClassStore,
					Message: "run_script's outputs were stored as " + stored + ", but the result had no room to name them"}); err != nil {
					return proto.ToolFinished{}, nil, tools.Result{}, err
				}
			}
		}
	}
	if pick != nil { // chooses, on redacted and escaped text, what is shown (Config.CompactAtCliff's widening)
		pick(&r)
	}
	fin = proto.ToolFinished{ID: b.ID, Outcome: proto.OutcomeOK, Result: r.Text, Redacted: kinds, Tokens: r.Tokens, Calls: r.Calls, RunMS: &runMS, Retrieval: r.Retrieval}
	if r.IsError {
		fin.Outcome = proto.OutcomeError
	}
	if room != nil {
		fin, full, err := s.fit(fin, r.Text, *room, len(note))
		fin.Result = withNote(fin.Result, note)
		return fin, full, r, err
	}
	if capBytes := s.cfg.MaxResultBytes - len(note); len(r.Text) > capBytes {
		full = []byte(r.Text)
		head, tail := wholeCut(r.Text, capBytes*3/4, capBytes/4)
		handle := store.HandleOf(full)
		omitted := fmt.Sprintf("\n[… %d bytes omitted …]\n", len(r.Text)-len(head)-len(tail))
		pages := ""
		if _, ok := s.cfg.Tools.Get("read_output"); ok {
			omitted = fmt.Sprintf("\n[… %d bytes omitted; read_output with handle %q pages them …]\n", len(r.Text)-len(head)-len(tail), handle)
			pages = fmt.Sprintf("; read_output with handle %q pages the output", handle)
		}
		fin.Result = head + omitted + tail
		if s.cfg.KeepErrorLines {
			if cut, ok := keepErrorLines(r.Text, capBytes, func(all, _ int) string {
				return fmt.Sprintf("; %d of %d bytes cut, lines that look like errors kept%s", all, len(r.Text), pages)
			}); ok {
				fin.Result = cut
			}
		}
		fin.Truncated, fin.Blob = true, handle
	}
	fin.Result = withNote(fin.Result, note)
	return fin, full, r, nil
}

// withNote appends a note to a result, after its last line; "" adds nothing.
func withNote(result, note string) string {
	if note == "" {
		return result
	}
	return strings.TrimRight(result, "\n") + note
}

// stream sends the conversation's next request, emitting deltas live, and retries a full server queue up to three
// times, waiting as the server asks (DESIGN §6.3, "Errors").
func (s *Session) stream(ctx context.Context, srv server.Server, req server.Request, reqSeq int64) (*server.Response, error) {
	onDelta := func(d server.Delta) {
		_, _ = s.record(proto.EvAssistantDelta, reqSeq, proto.AssistantDelta{Index: d.Index, Kind: d.Kind, Text: d.Text})
	}
	for attempt := 0; ; attempt++ {
		resp, err := srv.Stream(ctx, req, onDelta)
		var se *server.Error
		if err == nil || !errors.As(err, &se) || !se.Retryable() || attempt == 3 {
			return resp, err
		}
		if _, rerr := s.record(proto.EvError, reqSeq, proto.ErrorEvent{Class: "server", Message: se.Error(), Retrying: true}); rerr != nil {
			return nil, rerr
		}
		wait := se.RetryAfter
		if wait == 0 {
			wait = time.Second << attempt
		}
		if err := s.cfg.Sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ErrShutdown is the cause a turn's context is cancelled with when the daemon shuts down before the turn drained
// (core's Drain): its commands are killed, and the turn ends with stop reason shutdown.
var ErrShutdown = errors.New("the daemon is shutting down")

// ErrUserCancel is the cause a turn's context is cancelled with by session/cancel: the turn ends cancelled, and a waiting
// permission question is denied by the user. It is not a halt.
var ErrUserCancel = errors.New("the user cancelled the turn")

// Drain asks the session's turn to stop between steps, for a shutdown (DESIGN §6.1): the tool call running finishes, no
// other starts (each is answered not run), and the turn ends before its next request with stop reason shutdown. It
// lasts for the session's life, and may be called from any goroutine.
func (s *Session) Drain() { s.draining.Store(true) }

// notRun says why a call was not run once the turn's context is cancelled.
func notRun(ctx context.Context) string {
	if errors.Is(context.Cause(ctx), ErrShutdown) {
		return ErrShutdown.Error()
	}
	if h, ok := errors.AsType[*halt.Halted](context.Cause(ctx)); ok {
		return h.Error()
	}
	return "the user cancelled the turn"
}

// callKey identifies a tool call by its tool and its input, with the input's JSON normalised so a repeat with its keys
// in another order is the same call. A malformed input keys by its raw bytes.
func callKey(b proto.ModelBlock) string { return CallKey(b.Name, b.Input) }

// Snapshotter takes snapshots of the working tree (internal/snapshot.Shadow).
type Snapshotter interface {
	// Take returns the checkpoint's id, or "" and why there is none.
	Take(ctx context.Context) (id, why string)
	Prune(ctx context.Context) error
	// Staged reports whether a command that overwrites the index would lose content a snapshot doesn't hold.
	Staged(ctx context.Context) bool
}

// preImage stores the file an edit or write call is about to change in the blob store and returns the checkpoint that names
// it, nil for any other call or a path the call will refuse. The blob is durable before the caller records the event
// (ADR-004's ordering rule).
func (s *Session) preImage(b proto.ModelBlock) (*proto.Checkpoint, error) {
	if s.cfg.WS == nil || s.cfg.Blobs == nil {
		return nil, nil
	}
	rel, data, absent, ok := s.cfg.WS.PreImage(b.Name, b.Input)
	if !ok {
		return nil, nil
	}
	img := proto.FileImage{Path: rel, Absent: absent}
	if !absent {
		h, err := s.cfg.Blobs.Put(data)
		if err != nil {
			return nil, err
		}
		img.Blob = h
	}
	return &proto.Checkpoint{ID: b.ID, Workspace: s.cfg.WS.Root(), Files: []proto.FileImage{img}}, nil
}

// afterImage is the handle of the file an edit or write call named, as it is now, or proto.FileAbsent when no file is there;
// "" when it can't be read. A rewind compares it with the file to tell a change made outside tack.
func (s *Session) afterImage(b proto.ModelBlock) string {
	if s.cfg.WS == nil {
		return ""
	}
	_, data, absent, ok := s.cfg.WS.PreImage(b.Name, b.Input)
	switch {
	case !ok:
		return ""
	case absent:
		return proto.FileAbsent
	}
	return store.HandleOf(data)
}

// takeSnapshot takes the snapshot a bash call's permission decision reads, and returns what its checkpoint event would say:
// nil for any other call, or when the session keeps no snapshots. Pruning fails quietly, since a checkpoint kept too long
// costs only disk. Plan mode refuses bash before it could matter.
func (s *Session) takeSnapshot(ctx context.Context, b proto.ModelBlock) *proto.Checkpoint {
	if s.cfg.Snapshots == nil || s.cfg.Perms == nil || b.Name != "bash" || s.cfg.Mode == proto.ModePlan {
		return nil
	}
	if !s.pruned {
		s.pruned = true
		_ = s.cfg.Snapshots.Prune(ctx)
	}
	id, why := s.cfg.Snapshots.Take(ctx)
	s.cfg.Perms.Snapshotted = id != ""
	s.cfg.Perms.Staged = id != "" && s.cfg.Snapshots.Staged(ctx)
	return &proto.Checkpoint{ID: b.ID, Workspace: s.cfg.WS.Root(), Snapshot: id, Unavailable: why}
}

// bashCommand is a bash call's command line.
func bashCommand(b proto.ModelBlock) string {
	var in struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(b.Input, &in)
	return in.Command
}

// subset reports whether every string in a is in b.
func subset(a, b []string) bool {
	return !slices.ContainsFunc(a, func(s string) bool { return !slices.Contains(b, s) })
}

// endSnapshot ends what a snapshot answers: it was of the tree before that one command.
func (s *Session) endSnapshot() {
	if s.cfg.Perms != nil {
		s.cfg.Perms.Snapshotted, s.cfg.Perms.Staged = false, false
	}
}

// usageOf is the usage event of request n's response from server. Prompt is the whole prompt: InputTokens plus Reused
// when the server reports reuse (server.Usage), and then InputTokens is the prefilled share. A server that does not
// report reuse leaves Reused and Prefilled nil.
func usageOf(n int, srvName string, resp *server.Response) proto.Usage {
	reused, prefilled := 0, (*int)(nil)
	if resp.Usage.Reused != nil {
		reused = *resp.Usage.Reused
		p := resp.Usage.InputTokens
		prefilled = &p
	}
	var decodeTPS *float64
	if resp.Usage.OutputTokens > 0 && resp.Usage.DecodeMS != nil && *resp.Usage.DecodeMS > 0 {
		tps := float64(resp.Usage.OutputTokens) * 1000.0 / float64(*resp.Usage.DecodeMS)
		decodeTPS = &tps
	}
	var kv *proto.KVUsage
	if resp.Usage.KV != nil {
		kv = &proto.KVUsage{
			Reused:    resp.Usage.KV.Reused,
			Slot:      resp.Usage.KV.Slot,
			Match:     resp.Usage.KV.Match,
			Precision: resp.Usage.KV.Precision,
		}
	}
	return proto.Usage{
		Request:     n,
		Server:      srvName,
		ServerID:    resp.ServerID,
		Prompt:      resp.Usage.InputTokens + reused,
		Reused:      resp.Usage.Reused,
		Prefilled:   prefilled,
		KV:          kv,
		Interp:      resp.Usage.Interp,
		Output:      resp.Usage.OutputTokens,
		QueueWaitMS: resp.Usage.QueueWaitMS,
		TTFTMS:      resp.Usage.TTFTMS,
		PrefillMS:   resp.Usage.PrefillMS,
		DecodeMS:    resp.Usage.DecodeMS,
		DecodeTPS:   decodeTPS,
		WallMS:      int(resp.Usage.Wall.Milliseconds()),
	}
}

// formatRequestID formats "<session>.<n>" within goinfer's X-Request-Id grammar ([A-Za-z0-9._-]{1,64}).
func formatRequestID(sessionID string, n int) string {
	if sessionID == "" {
		return ""
	}
	suffix := fmt.Sprintf(".%d", n)
	var b strings.Builder
	maxPrefix := 64 - len(suffix)
	for i := 0; i < len(sessionID) && b.Len() < maxPrefix; i++ {
		c := sessionID[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	b.WriteString(suffix)
	return b.String()
}

// computedTokens is what the server computed for u: its prefilled share and output when it reports reuse, else the
// whole prompt and output. Budgets count this.
func computedTokens(u proto.Usage) int {
	if u.Prefilled != nil {
		return *u.Prefilled + u.Output
	}
	return u.Prompt + u.Output
}

// Tokens is what the server computed for the session's requests so far, as its budget counts them: a task's caller
// counts a child session's toward its own (tools.SubagentAnswer).
func (s *Session) Tokens() int { return s.tokens }

// ToolCalls is the tool calls the session has run so far, as its budget counts them: a task's caller counts a child's
// toward its own.
func (s *Session) ToolCalls() int { return s.calls }

// Limit tightens the session's budget before a turn: a task's child is held to what its parent has left
// (loop.RemainingFrom). Every limit must stay positive.
func (s *Session) Limit(b Budget) { s.cfg.Budget = b }
