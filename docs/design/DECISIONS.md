# Decisions

Architecture decisions, one entry each: the decision, the alternatives considered, and the consequences. The owner's
decisions from the design review are in `DESIGN.md` §1 (D1–D13); new ones are recorded here as `ADR-NNN` once work
starts.

## ADR-001 — Swift types come from tack's own small generator, not goduct

**Status:** decided 2026-10-16 (P0; DESIGN §9.3 left it open); **superseded 2026-12-25 by ADR-015** (`apps/desktop` is
written in Go on Wails v3.2 FluidUI and imports `internal/proto` directly; `internal/proto/swiftgen`, `tools/protogen`
and `apps/macos` are retired).

**Question.** Can goduct's intermediate representation take a Swift emitter, or does tack write its own generator?

**What goduct is** (read at goduct `4c5c458`, v0.6.1): a Go-handlers-to-TypeScript generator. Its IR
(`internal/ir/ir.go:API`) is built around HTTP routes: `Route` with method, path, path/query/header params, body and
response types; `TypeDef` for structs, string enums and aliases. The analyzer (`internal/analyzer/analyze.go:Analyze`)
loads packages with `golang.org/x/tools/go/packages` and discovers types only by walking out from functions annotated
`goduct:route`.

**Why not goduct.**

- The IR is in an `internal/` package, so tack cannot import it. Using it means changing goduct to export the IR and
  analyzer, in goduct's repo, on its schedule.
- tack's protocol has no HTTP routes. It is JSON-RPC methods plus an event stream. goduct would need a second way to
  seed type discovery (a method table), which it does not have.
- tack's events are a tagged union: `Event.Payload`'s shape is fixed by `Event.Type`. goduct's IR has no discriminated
  union (`KindUnion` is a generic-constraint union), and the Swift side needs one (`enum EventPayload`).
- It would bring `golang.org/x/tools` into tack's module for a job reflection does in about 300 lines.

**Decision.** `internal/proto/swiftgen` reflects over `proto.Methods` and `proto.EventTypes`, which are the same tables
dispatch and the fixture conformance test use. Reflection sees exactly what `encoding/json` sees: tag names, `omitempty`
and pointers. `go run ./tools/protogen` writes `apps/macos/Sources/TackProto/Proto.generated.swift`. A Go test fails
while that file is stale, and on macOS CI a Swift check decodes and re-encodes every fixture event.

**Consequences.** Doc comments do not carry into Swift; `go/doc` can add them when the app wants them. Timestamps are
strings on the Swift side for now. JSON Schema, and a C++ emitter for the Qt app (DESIGN §18), would be further
emitters over the same walk. If goduct later exports its IR and gains unions, revisit.

## ADR-002 — `assistant.message` keeps the model's raw content

**Status:** decided 2026-10-16. DESIGN now records it (§9.3 and Appendix B, from the second design review), with one
refinement: rendered blocks are derived from the raw content and are not stored in the event at all.

DESIGN §9.3 and Appendix B have `assistant.message` carry rendered blocks (paragraph, heading, code with highlight
spans). Rendered blocks cannot rebuild the request history byte for byte. The next request must resend exactly what
the model produced, or goinfer's cached prefix is lost (§7.2) and "the log is the truth" (principle 4) fails for the
model's view.

**Decision.** `assistant.message` carries `content`: the model's blocks (text, thinking with signature, tool_use) exactly
as the server returned them, which is what the loop sends back. Rendered blocks for clients are derived from it when
`internal/render` lands, and are not stored in the log. `tool.finished` likewise carries `result`, the exact text the model
received, with the full output in the blob store.

## ADR-003 — The fixed-prompt budget is a fifth of the served window; per-turn budgets are larger

**Status:** decided 2026-10-16 by the owner; reconsider as goinfer serves larger windows.

**Context.** DESIGN §2.3 proposed a fixed 3,000-token budget for tack's fixed prompt (system instructions plus tool
schemas). The owner judged the defaults too tight for real users. Two different budgets were in play:

- The fixed-prompt budget caps tack's own overhead, which every request carries. Raising it does not give the user
  anything; it shrinks the user's share of the window.
- The per-turn budgets (`[run]` in `config.toml`) are what a user feels: output per reply, requests and tool calls per
  turn, wall time.

**Decision.**

- **The fixed-prompt budget is a fifth of the served window** (`internal/loop/budget.go:FixedPromptBudget`): 3,276
  tokens at the 16k design window, about 6,500 at 32k. The user's share of any window stays at least four fifths, and
  a larger window from better hardware or a better goinfer raises the cap without a design change.
  `TestFixedPromptBudget` holds the prompt to the budget at the 16k design window. It measured 447 tokens when this was
  decided.
- **Per-turn defaults:**

  | setting | was | now |
  |---|---|---|
  | `max_requests` | 12 | 40 |
  | `max_tool_calls` | 24 | 100 |
  | `max_wall` | 10m | 30m |
  | `max_tokens` | 1024 | 2048 |

  `max_tokens` stops at 2048 because output comes out of the same window: 4,096 would leave only 12k of a 16k window
  for the prompt.

**Why the window stays small.** The only agent setup measured working is Qwen2.5-7B q4_k_m at 16k on nobara's 8 GB
card, which refuses the model at 24k. On the Mac, E0's fit check on 2026-10-16 admitted the same model at 16k with
0.2 GB of goinfer's plan left for prefill. Turns are prefill-heavy, and the fixed prompt is re-prefilled on every cache
break. Small models also follow instructions less well as the context grows. The window is the hardware's limit, not
a product choice.

## ADR-004 — The session log survives power loss: F_FULLFSYNC everywhere, directory entries included

**Status:** decided 2026-10-16 by the owner.

**Question.** How durable does the session log need to be? Data written but not synced already survives a daemon
crash; only a kernel panic or power loss loses it. On darwin, Go's `File.Sync` is `F_FULLFSYNC`, which flushes the
drive's cache (go1.27.2 `src/internal/poll/fd_fsync_darwin.go`). The store pays it at every turn boundary
(`user.message`, `turn.end`) and before every tool runs (`tool.started`).

**Measured** on the M1 Pro, 2026-10-16 12:56 PDT, memory pressure normal, an idle disk: 300 syncs per method, each
after a 1 KiB append to a file in `~/tack-runs` on the volume that holds tack's state directory.

| method | p50 | p99 | max |
|---|---|---|---|
| `F_FULLFSYNC` (`File.Sync`) | 4.0 ms | 9.5 ms | 25 ms |
| `fsync(2)` | 0.08 ms | 0.9 ms | 5.4 ms |
| `F_BARRIERFSYNC` | 0.6 ms | 1.5 ms | 4.6 ms |

On a GitHub macOS runner (run 38958679509), one turn's syncs took 36 ms (`user.message`), 4.6 ms (`tool.started`) and
17.5 ms (`turn.end`).

**Options.** (a) `F_FULLFSYNC` everywhere; (b) plain `fsync(2)`, which leaves data in the drive's volatile cache; (c)
`F_FULLFSYNC` at turn end and plain `fsync` before tools.

**Decision: (a).** A 10-tool turn makes 12 syncs, about 50 ms at p50 and about 115 ms at p99. Model turns take seconds
of prefill, so that is 1–2% at most.

- **The sync before a tool protects against side effects repeating.** If `tool.started` is lost to power loss, the log
  can lose the call and the model's response with it. On resume the model is asked again and may re-run a command
  that already ran, which DESIGN §6.1 forbids.
- **(b) can reorder.** A later block can survive power loss while an earlier one is lost. That leaves a malformed line
  mid-file, which the store refuses to open rather than guess at.
- **(c) weakens the one sync that matters most.**
- If sync time ever shows in a turn's profile, the fallback is `F_BARRIERFSYNC`, not plain `fsync`. It keeps writes in
  order, so the torn-tail repair still holds.

**Directory entries are part of the promise.** A synced file is unreachable after power loss if its directory entry
was lost. The store therefore syncs the containing directory after:

- every directory it creates (`internal/store/dirsync.go:mkdirAllSynced`, the parent of each new directory, top
  down);
- creating a session's `events.jsonl` (`Store.Create`);
- renaming a blob into place (`Blobs.Put`).

The rule is that **a blob, directory entry included, is durable before any event that refers to it is synced.** `Put`
returns only after both syncs, and callers put a blob before appending the event that names it.

**Tests that hold it:**

- `TestAppendFsyncsExactlyWhereRequired` fails if the sync on a turn boundary or on `tool.started` is removed.
- `TestDirectoryEntriesAreSynced` and `TestBlobDirSyncFollowsTheRename` fail if any of the three directory syncs is
  removed.

**Closed 2026-10-16: syncs during a goinfer cache write.** The open item was to measure `F_FULLFSYNC` once while
goinfer wrote a large cache file. The 9.5 ms p99 above is from an idle disk, and goinfer's first load of a model
writes gigabytes beside it.

`tools/synctime` timed 300 syncs per method while goinfer-serve (Metal, `0e598d3f`) did its one-time transcode of
gemma-2-2b `Q8_0` into a new Metal cache. All 900 samples fell inside the write. They span its first 1.8 s.
Records: night job `tack-adr004-synctime`, `~/tack-runs/synctime/synctime-2026-10-16T20-45.json`.

| method | p50 | p99 | max |
|---|---:|---:|---:|
| `F_FULLFSYNC` (`File.Sync`) | 4.5 ms | 12.6 ms | 36.8 ms |
| `fsync(2)` | 0.04 ms | 0.38 ms | 0.76 ms |
| `F_BARRIERFSYNC` | 0.74 ms | 2.6 ms | 3.5 ms |

Under the owner's rule, tens of milliseconds closes the item, and decision (a) stands. Hundreds of milliseconds would
have gone to the owner with the barrier figures.

## ADR-005 — The sandbox allows loopback, except ports already listening when a command starts

**Status:** decided 2026-10-18 by the owner, **held 2026-10-21 and not on `main`**: see "Implementation blocked"
below. The sandbox denies loopback. The plan was to build it after the calibration baseline
(`docs/measurements/e1-calibration-preregistration-2026-10-18.md` §4.3) and measure it there as its own amendment.

**Question.** DESIGN §6.6 denied the network outright through P4, loopback included. Should a sandboxed command be able
to use loopback?

**What showed it.** In the A1 run of 2026-10-18 (`docs/measurements/e1-pilot-a1-2026-10-18.md`), `go test ./...` on
ken failed `internal/modelfetch`: its `httptest` server could not bind `[::1]:0`. Any repository whose tests start a
local server fails the same way under tack, and did not under opencode, which runs with no sandbox.

**The risk.** Loopback reaches every local listener, not just the command's own. On the owner's Mac on 2026-10-18
that meant:

- VS Code Remote-SSH's SOCKS proxy to nobara (`ssh -D 50814`), a route to the whole outside network;
- ssh port forwards;
- VS Code and Claude Code helper servers;
- AirPlay.

**Options.**

- (a) Keep loopback denied.
- (b) Allow all of loopback.
- (c) Allow loopback, but deny every port already listening when the command starts.

**Decision: (c).**

- Each command's profile is built when the command starts (`sandbox.Wrap`). The deny-list is read then, from the
  kernel's socket table.
- A test's own server binds port 0 after that, so it is allowed.
- Off loopback, everything stays denied: outside addresses, DNS and UDP.

**Escape tests, each red first:**

- an outside address;
- a listener started before the command;
- an ssh `-D` SOCKS proxy;
- DNS and UDP to the outside.

**Known gap, accepted by the owner.** A listener started outside the sandbox while a command runs is reachable from
that command. `TestLoopbackGap_ListenerStartedDuringCommand`, on branch `c6-43-loopback`, demonstrates it.

**Implementation blocked, 2026-10-21 (owner).** Seatbelt cannot restrict listening to 127.0.0.1: a host in a network
rule can only be `*` or `localhost`, and its `localhost` covers every address of the machine, the Tailscale address
included. Inbound is checked only at `listen`, by local address.
- **What was shown.** The built form (each ephemeral port allowed by name, for `go test` commands only) let a test
  server inside the sandbox listen on all addresses, and nobara connected to it over Tailscale.
- **Where it is kept.** The code, its escape tests and the failing cross-machine test are on branch `c6-43-loopback`.
  The record is `docs/measurements/e1-calibration-c6-43-held-2026-10-21.md`.
- **The known cost of leaving loopback denied:** tests that start a local server fail in the sandbox. ken's
  `internal/modelfetch` is the case seen: `httptest: failed to listen on a port: listen tcp6 [::1]:0: bind: operation
  not permitted`.
- **Open design question:** run `go test` outside Seatbelt, in a VM, or under a port-scoped firewall rule.

## ADR-006 — E1 runs with snapshots on

**Decided by the owner (Francis, 2026-11-04):** the E1 calibration and its arms run with `snapshots` on, as the released tack
does. The eval should measure what ships, and users will run with snapshots on.

- **What it changes.** Commands a snapshot can undo (`git reset --hard`, discarding `git checkout` and `git restore`, `git clean -f`,
  `rm -r` inside the workspace) stop asking, and in E1 an ask is a refusal. So runs from here on see fewer permission questions than
  earlier runs, which were refused. Both arms of a comparison get the same change.
- **Not directly comparable.** Runs from here on are not directly comparable with earlier snapshot-off runs. A comparison across the
  two periods must say so. A comparison inside one period is unaffected.
- **What it adds.** A `checkpoint` event per bash call in each log, and a shadow repository per workspace under the state directory.
  The cost per command is in DESIGN §6.8. Workspaces over `snapshot_max_bytes` (ken is one) get no snapshot, and the guard keeps
  asking there, so the setting does not engage on every task.
- **What was recommended against.** The recommendation was to keep it off, because the recorded ask rate (1 of 1,207 bash calls)
  says it should not move a pass count, and a setting that engages on some tasks only is a poor thing to hold fixed. The owner chose
  to match what ships.
- **Done (2026-11-05).** The A1 pilot's config (`internal/eval/pilot/tack.go`) now sets `snapshots = true`, and `TestE1RunsWithSnapshots` asserts it.

## ADR-007 — `.agents/knowledge/` pages, read on demand, off in measured runs

**Decided by the owner (Francis, 2026-11-08, through the coordinator at 15:01):** build `.agents/knowledge/` in P1's
instruction-file step (DESIGN §2.5, §6.7 "Memory across sessions"; `docs/design/p1-notes.md`, step 5), as the minimal
slice `mbp2-tack-p1s5` proposed.

- **The pages.** Markdown files under `.agents/knowledge/`, one page per file, package or subject. A page's frontmatter
  names its title and its pins: each a file from the workspace root and the sha256 of that file's content (a prefix of
  at least 12 hex digits). The page records the hash itself, the way ledger items are anchored (§7.5), so tack keeps no
  state of its own about pages. A pin that leaves the workspace is dropped.
- **The harness loads them; the model needn't ask.**
  - The first message carries only a short index of titles, capped at 2% of the window.
  - A page loads when a tool call reads or edits its pinned file, at the tail of that call's result. That's the same
    hook as instruction sections (`loop.Config.Sections`), drawing on the same cumulative 15% budget, and a compaction
    that stubs the result frees the page's share.
- **A stale page isn't loaded as fact.** When a pinned file's hash doesn't match as the session begins, or the pin
  records none, the page is named as possibly out of date and its body stays out. No model call is involved.
  Freshness is judged once, at the session's start. The loop asks only after a call has run, so judging it then would
  make every edit of a pinned file stale its own page; the session's own edits don't make a page stale midway. A
  reopened session reads freshness back from its log (the index marks a stale page), so a resume doesn't judge again
  over a tree the session has edited.
- **One budget.** Pages, the index and instruction sections draw on one 15% budget. The index is priced first, at its
  2% cap and within what's left, and the instruction file gets the rest. A page that doesn't fit is named once, and
  loads at a later matching call once a compaction makes room.
- **Off in measured runs.** It's `[run] knowledge`, default off, and it isn't a `pilot.RunSettings` name, so no E1 arm
  can turn it on (`TestArmsRunWithKnowledgeOff`). One run's notes must never reach another.
- **Not in this slice:**
  - writing pages back, which waits for edit approval (p1-notes, step 5);
  - pins to a symbol (`file#Symbol`);
  - loading through ken from the user's message, which waits for ken's exact `SearchFiles`
    (`docs/measurements/searchfiles-exactness-goinfer-2026-11-08.md`);
  - a helper that writes a pin's hash. Until there is one, a pin's hash is `sha256sum`'s output, or a prefix of it.
- **Code:** `internal/window/knowledge.go:Knowledge`, `internal/core/core.go:Options.Knowledge`.

## ADR-008 — The repository is public from 2026-11-10, under MIT

**Status:** decided 2026-11-10 (owner). Replaces DESIGN §1's D4 as decided on 2026-10-16: "private until P2's exit, then
public, MIT".

**Why now.** D4 held the repository private until the context bets had a measured answer. What forces the date is
GitHub Actions: a private repository's minutes are limited, and that limit had already taken the macOS runner off every
push and pull request (owner, 2026-10-19). A public repository does not pay for standard runners.

**Decision.** tack is public under the MIT license (`LICENSE`), like ken, before P2's exit.

**Alternatives.** Stay private and keep the reduced CI; or pay for minutes. Neither was taken.

**Consequences.**
- The repository opens before its claims are measured. The README carries a status section that says tack is
  pre-release, and gives the calibration results as the records in `docs/measurements/` have them, including the screens
  that showed nothing. It claims nothing the records do not.
- `SECURITY.md` says how to report a vulnerability.
- Nobara's tailnet address is replaced by a placeholder in the tree. History is not rewritten for it: the address is
  reachable only inside the owner's tailnet.
- The macOS runner can return to every push and pull request. That change to `ci.yml` is separate and the owner's.
- A third-party notice file is not needed while tack ships source only (every dependency is MIT, BSD, Apache-2.0 or
  dual BSD/MPL-2.0, and none is vendored). It becomes needed with the first binary release (P4), which redistributes
  Apache-2.0 dependencies, goinfer's server and ken's embedding model.

## ADR-009 — One keyboard scheme for the TUI and the app; a question waits a second before it takes keys

**Status:** decided 2026-12-03 (owner). The wait (3) and the TUI's command table are built. The scheme is
`docs/design/proposal-keyboard-nav-2026-12-01.md`; these are the answers to its §10.

**Decision.**
1. The app's command palette opens with ⌘K, not VS Code's ⇧⌘P.
2. In the TUI, Tab moves from the composer into the transcript when no popup is open, and back.
3. A question ignores a, s, d and e for its first second on screen, in both clients.
4. One press of Esc ends a running turn, however long it has run.
5. In the app, the approval letters work only on a focused question. No chord allows anything from elsewhere.
6. The wait (3) is built first, ahead of the rest.

**Why a second.** Today a question that opens while the owner is typing is answered by the next a, s, d or e typed. The
proposal's 400 ms is shorter than it can take to notice a question and stop. Waiting for a pause in typing was offered and
not chosen.

**Consequences.** Every question takes at least a second to answer by key. Typing on past the second can still answer one.

## ADR-010 — Dreaming writes checked statements, never pages; the summary is measured before it changes

**Status:** decided 2026-12-03 (owner). Nothing is built. The reasons are in
`docs/design/proposal-statements-and-sources-2026-12-01.md`; these are the answers to its §7.

**Decision.**
1. DESIGN §6.7 says now, before dreaming is built, how it writes: one-line statements that code checks and applies.
2. M0 runs: a count of what the compaction summary's rewrites lose, on C12's logs, with no model call.
3. If fewer than 3 of 30 vanished lines read by hand are lost, the summarizer stays as it is. Otherwise S1, statements for
   the summary, is built behind a setting that is off.
4. A line dreaming ends leaves the page. There is no History section.
5. The model's own prose is never a source for a fact about the code.

**Consequences.** M0's rule gates an experiment, not a setting, so it has no registration. A page can't hold a conclusion
that no single source states.

**M0's result (owner, 2026-12-03).** 3 of 30 were lost, 2 of them to the summarizer's reply cap, which is since fixed. S1 is
held until M0 is repeated on logs made with the fix (`docs/measurements/m0-summary-lines-2026-12-03.md`).

**The repeat (owner, 2026-12-04).** 6 of 30 were lost with no reply cut off, so S1 goes ahead, behind a setting that is off.
Its design is approved before it is built.

## ADR-011 — `tack` opens on a picker when the workspace has earlier sessions

**Status:** decided 2026-12-03 (owner), and built (`internal/tui/picker.go`, `cmd/tack/pick.go`).

**Decision.**
1. The picker shows whenever the workspace has earlier sessions, not behind a flag. "New session" is selected, and typing
   starts one, so starting fresh costs one key or none. `-mode` skips the picker, since it is for a new session.
2. A session left in `auto` opens in `ask`. Choosing a row never puts the screen in `auto`; Shift+Tab does, with its
   confirmation. A session whose turn is still running keeps its mode, because a mode cannot change during a turn.
3. `/sessions`, which would open the picker while a session is on screen, comes later. A connection cannot stop watching one
   session yet, so until then the owner leaves and runs `tack` again.

**Consequences.** Opening an idle `auto` session moves it to `ask` for every screen on it. `pending` rarely shows in the
picker: a question ends when its last watcher leaves, so one is open only in a session another screen has.

## ADR-012 — The summarizer writes statements, and tack applies them (S1)

**Status:** decided 2026-12-04 (owner). Built (`internal/loop/statements.go`). M1 ran the same day and its
rule says drop (`docs/measurements/m1-summary-statements-2026-12-04.md`). **Kept as an opt-in** (owner, 2026-12-04): the
code and its setting stay, off by default and in no profile.
The reasons are in `docs/design/proposal-summary-statements-2026-12-04.md`.

**Decision.** Behind `[run] summary_statements`, off by default, a summarizer call answers with lines to add, change or end,
and tack edits the body. A line no statement names stays, byte for byte.
1. The body is limited to 6,000 bytes. Over it, the oldest "Done" lines go, then the oldest "Files" lines, and no others.
2. A `change` or `end` under "Constraints" or "Decisions" quotes the turns just read, word for word, and code checks it.
   Elsewhere no quote is needed. "Goal" can be changed, not ended.
3. A new line naming a path or symbol tack has not seen is counted, not dropped.

**Consequences.** Lines can now stay too long instead of vanishing, so M1 counts stale lines as well as lost ones.

## ADR-013 — The daemon's sessions default to `interactive-v1`; a task tack runs itself keeps `bundle-v1`

**Status:** decided 2026-12-07 (owner). Built (`internal/config/config.go:SessionProfile`, `config.LoadSession`,
`cmd/tack/daemon.go:daemonConfig`).

**Decision.** A config that names no `[run] profile` gets `interactive-v1` when the daemon loads it, so the TUI, `tack run
--daemon` and every other client's conversations get it, and `bundle-v1` when tack runs a task in its own process (`tack
run`, `tack fix`). A profile the file names wins in both. The eval and pilot runners pin `none`, so no registered arm
moves.

**Why without a registered screen.** CLAUDE.md asks for one before a default moves; the owner chose not to wait. On the
driven suite, `bundle-v1` answered 8 of 20 prompts and ended 12 at a full window; `interactive-v1` answered 15 and filled
the window in none (`docs/measurements/e1-interactive-live-2026-12-07.md`). That is one run on one model, not interleaved,
so the evidence is weak. But the alternative is a conversation that stops answering. On one-turn tasks the same settings
raised no pass rate and cost time (C9, C10, C12; `docs/design/proposal-interactive-profile-2026-12.md` §4), which is why a
task tack runs itself keeps `bundle-v1`.

**Consequences.** A daemon session waits longer for a compaction's summary and the cold prefill after it. `interactive-v1`
stays unmeasured and may change until it is measured. `tools/drivesessions` loads its config as the daemon does, and its
example config names `bundle-v1`, so its logs stay replayable.

## ADR-014 — Usability defaults for OpenAI-compatible servers, Seatbelt toolchains, interactive tools and TUI keys

**Status:** decided 2026-12-23 (owner).

**Context.** A cold-start usability audit across `openai-remote` servers (Ollama, LM Studio, `llama-server`), daily
macOS toolchain builds inside Seatbelt, multi-turn `interactive-v1` conversations, and the terminal UI found four gaps
requiring product decisions:

1. OpenAI-compatible `/v1/models` endpoints rarely report a context window or a `-fast` thinking-off alias, leaving
   `fit_window` and compaction inactive and dropping model-written compaction summaries.
2. Common macOS developer toolchains (Homebrew, rustup/cargo, pyenv/uv, nvm/volta/fnm, Xcode/CLT caches) read from user
   toolchain directories or write per-run cache files outside Go's `GOCACHE`, while Seatbelt still cannot scope
   loopback listeners safely (`ADR-005`).
3. `read_output` (needed to page truncated tool results, especially under `lean_results`) and `todo` were built in
   `internal/tools` without being wired into interactive sessions, while `bundle-v1`'s tool schema is frozen by its
   calibration record and `ask_user` has no attended question UI yet.
4. In the TUI, `Ctrl+C` exited the client immediately even with an unsent composer draft or an active turn, and typing
   `a`, `s`, `d` or `e` into a non-empty composer more than one second after an inline approval arrived answered the
   approval instead of inserting text.

**Decision.**

1. **Optional `ctx` fallback and main-model summarization fallback.** `openai-remote` and `goinfer-remote` servers
   accept an optional non-negative `ctx` in `config.toml` (`internal/config/config.go:Server.Ctx`) used as the fallback
   context window whenever `/v1/models` reports none (`0`); a server-reported window still wins. When no `-fast` alias
   is listed by the server, compaction summarization falls back to the main model with thinking disabled instead of
   skipping model summarization.
2. **Toolchain Seatbelt roots and denial attribution, with network strictly denied.** Seatbelt widens read access to
   standard local toolchain roots and routes mutable tool caches into the session's `$TMPDIR` while keeping
   `SecNetwork` strictly `(deny network*)`, loopback included (preserving `ADR-005`'s hold until a port-scoped or VM
   mechanism exists). When a sandboxed command fails on a permission or network error, its result appends a
   `[tack sandbox note]` line attributing the sandbox boundary so neither the model nor the user mistakes it for a code
   bug.
3. **`read_output` and `todo` in `interactive-v1` only.** Sessions running under `interactive-v1` enable `read_output`
   and `todo`. `bundle-v1` and `none` keep their exact calibrated tool set unchanged, and `ask_user` remains disabled
   in all profiles until attended client UI supports answering it.
4. **TUI `Ctrl+C` and composer approval guard.** Pressing `Ctrl+C` in the TUI clears a non-empty composer draft first,
   or cancels a running turn when the composer is empty, exiting only when idle with an empty composer. Single-letter
   approval keys (`a`, `s`, `d`, `e`) act on a pending approval only when the composer is empty (in addition to
   `ADR-009`'s one-second initial guard), so typing a follow-up draft never answers a permission prompt.

**Consequences.** OpenAI-compatible local servers gain window fitting and summarizing compaction once `ctx` is set on
`[servers.<name>]` (`tack doctor` warns when a server reports no window and `ctx` is unset). `bundle-v1`'s fixed-prompt
token count and E1 replay byte-identity do not move; `interactive-v1`'s fixed prompt grows by `read_output` and `todo`
and stays within `ADR-003`'s fixed-prompt budget. Answering an approval by single-letter shortcut while a draft sits in
the composer requires clearing or sending the draft first.

## ADR-015 — Cross-platform Go desktop app on Wails v3.2 FluidUI (`apps/desktop`), retiring SwiftUI and Qt

**Status:** decided 2026-12-25 (owner). Supersedes ADR-001, replaces DESIGN §11's macOS-only SwiftUI stack and retires
DESIGN §18's post-P5 Linux Qt / MyGo / MIQT plan. Built (`apps/desktop`, `cmd/tack/desktop.go`).

**Context.** DESIGN §11 and §18 planned two separate GUI toolchains after the Go CLI/TUI: a macOS-only SwiftUI + AppKit
client (`apps/macos`, requiring `internal/proto/swiftgen`, `tools/protogen`, XcodeGen and SwiftPM) and a post-P5 Linux
Qt 6 / MyGo / MIQT client (`apps/linux`). Wails v3.2 (`github.com/wailsapp/wails/v3@v3.2.0`) compiles with
`CGO_ENABLED=0 -tags purego` on both `darwin/arm64` and `linux/amd64` and offers both a pure-Go GPU widget toolkit
(**FluidUI**: Metal on macOS, GTK 4.12+ OpenGL on Linux Wayland/X11, built-in agent widgets, headless `WAILS_SHOT`
screenshots and `WAILS_FLUIDUI_MCP` UI automation) and a system WebView host.

A side-by-side benchmark (`docs/measurements/wails-v3-gui-spike-2026-12-25.md`, code preserved on branch
`spike/wails-v3-gui`) measured both arms up to 2,000 transcript blocks on M1 Pro (16 GB, macOS 26.7.3) and on `nobara`
(KDE Wayland, RTX 2070 SUPER 8 GB alongside `goinfer-serve` holding `Qwen3.6-35B-A3B` at `-ctx 32768`, 6,804 MiB VRAM).
FluidUI's virtualized renderer ran at 117.4 FPS (`0.50 ms` CPU draw) on M1 Pro and 59.9 FPS (`0.59 ms` CPU draw, `+15`
to `+82 MiB` VRAM, zero CUDA OOM) on `nobara`, while its variable-height `MessageScroller` lacked built-in
virtualization past ~120 blocks. Windowing `MessageScroller` in Go to mount the trailing 42 blocks and paging older
history on demand in 30-block chunks via `MessageScroller.Prepend` (`apps/desktop`) measured `223 ms` launch, `106.3
FPS`, `2.72 ms` p50 / `3.56 ms` p95 `draw_cpu_ms` (`< 16 ms` §11.9 budget) and `356.4 MB` physical footprint at 2,000
blocks. After comparing both live UIs side by side, the owner chose pure-Go FluidUI.

**Decision.**

1. **One pure-Go desktop client (`apps/desktop`).** `apps/desktop` builds `tack-desktop` on Wails v3.2 FluidUI with
   `CGO_ENABLED=0 -tags "purego production"` for both `darwin/arm64` (macOS 26 Metal) and `linux/amd64` (GTK 4.12+
   OpenGL on Wayland/X11).
2. **Separate binary and nested Go module.** `apps/desktop` keeps its own `go.mod` (`replace
   github.com/townsendmerino/tack => ../..`) and imports only client-safe leaf packages (`internal/proto`,
   `internal/config`, `internal/commands`, `internal/proc`). Keeping `tack` (`./cmd/tack`) and `tack-desktop` as two
   binaries preserves `tack`'s static Linux ELF invariant (`tools/relbuild`, no `PT_INTERP` or GUI library dependency on
   headless servers) and keeps Wails out of root `go.mod`. `tack desktop` in `cmd/tack` is a thin launcher that execs a
   sibling or `PATH` `tack-desktop` binary.
3. **Windowed transcript tail.** `apps/desktop` mounts at most `DefaultMountTail = 42` blocks initially in
   `fluidui.MessageScroller` and prepends older turns in `PageStep = 30` chunks via `MessageScroller.Prepend` until
   upstream FluidUI virtualizes variable-height message lists.
4. **Retire Swift and Qt placeholders.** `apps/macos`, `apps/linux`, `internal/proto/swiftgen`, `tools/protogen` and
   macOS CI's `swift fixture check` are removed. CI verifies `apps/desktop` (`gofmt`, `darwin` and `linux` `go vet`,
   tier-0 fold/guard/daemon-RPC tests, and `darwin/arm64` + `linux/amd64` zero-cgo production builds) on every pull
   request.

**Consequences.** Protocol changes compile-check directly against `apps/desktop` with no code generator (`R7` and `R8`
drop sharply), and Linux gets the same native desktop app as macOS immediately instead of waiting past P5. Accepted
trade-offs relative to WebView: a ~31–33 MB stripped desktop binary, ~356 MB Metal physical footprint on macOS (above
§11.9's original 300 MB target, driven by Metal `IOSurface` backbuffers), `+15–82 MiB` OpenGL VRAM on `nobara`, and
explicit tail paging on 42+ step transcripts.
