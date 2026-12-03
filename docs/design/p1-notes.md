# P1 notes

<!-- citations-at: 5a1e79b -->

Findings for P1 (DESIGN §16), recorded as they arrive from P0's runs and measurements. Each one is an input to P1's
work, with its evidence. Decisions still go in `DECISIONS.md`.

## P1's order and decisions (owner, 2026-10-17)

The order the owner approved, each step with its exit check:

1. **File tools:** `edit`, `write`, `read_output`, `todo`, `ask_user`, with the path and error rules below applied to
   every path-taking tool (`read`, `glob` and `grep` too).
   - **Exit:** a tier-0 test per tool; a missing relative path to each path-taking tool gets the guidance and no
     absolute host path; `edit` refuses a region that changed since the model last saw it (§7.5);
     `TestFixedPromptBudget` re-recorded under budget.
2. **Permissions, sandbox, `tackd shell`, `bash`:** the modes, the rules, the run-time recheck, Seatbelt from
   `(deny default)`, secrets, halt and budgets.
   - **Exit:** a build-tagged escape test per §6.6 hole, each seen red first. **The network stays fully denied, with
     an escape test proving it.**
3. **Checkpoints and rewind:** pre-images, a shadow-repo snapshot before `bash`, rewind as restore plus fork.
4. **Daemon with auto-spawn:** lock, socket and token, subscribe, crash recovery, drain, versions; the goinfer child
   under the daemon.
   - **nobara on demand** (owner, 2026-10-17; DESIGN §8.2). A systemd user unit with socket activation on nobara is
     preferred; otherwise the daemon runs the start script over ssh.
   - It unloads after an idle timeout (15 minutes by default, a `config.toml` setting).
   - The start refuses while goinfer's timing lock is held, and tack reports nobara as busy and offers the Mac's
     model.
   - The TUI's status shows the first request's load ("loading model on nobara").
   - Until this step, nothing runs on nobara by day.
5. **Instruction files by section on ken v1.10.0**, pinned at the start of this step.
   - By day: an exactness check of `SearchFiles` on goinfer. **Done 2026-11-08: not exact.** 63 of 94 answers differ
     over about 80,000 chunks (`docs/measurements/searchfiles-exactness-goinfer-2026-11-08.md`). **ken v1.13.0 (2026-11-09)
     is exact:** 94 of 94. tack pins it, and ken's route to sections is wired (`window.Instructions.ForHits`), behind
     `[run] section_search`, default off until the night latency run reads.
   - At night: `SearchFiles`'s latency on goinfer. Its run spec is in the same record, and its tool is built
     (`tools/searchfileslat`). It is not queued yet.
   - **Decided** (ADR-007, 2026-11-08; proposed in DESIGN §2.5, 2026-10-29): read `.agents/knowledge/` files when the repo has them, on demand like
     rule sections. Writing learnings back waits for edit approval and is not in this step.
6. **Compaction, subagents, the usage table.**
   - **The summarizing step (DESIGN §7.6), in slices behind default-off `[run]` settings** (coordinator, 2026-11-09,
     logged for the owner, who can overrule before the E1 registration):
     - **Trigger:** summarize when masking at 75% of the window cannot bring the prompt under 75%; the oldest half of
       the turns before the last 3 requests is summarized. §7.6's dead-weight trigger waits for P2's ledger.
     - **The record:** `proto.Compaction` gains `Summary` and `Summarized` (the seqs replaced), fields added only.
     - **The place:** the summary is the first user message after the system prompt, with the task word for word in
       it; the system prompt stays byte-identical.
     - **Built so far:** the anchor list, the fallback summary and the headings check (`internal/loop/summary.go`); the
       summarizer call (`loop.Summarize`): the thinking-off alias the server lists, in chunks of about 4,000 tokens, each
       updating the last body, any failure keeping the previous body and a reply cut off by its token limit losing only its
       unfinished line; the record and its replay
       (`proto.Compaction`'s `Summary` and `Summarized`, `server.Conversation.Summarize`, `loop.Rebuild`); and the live
       step behind `[run] summarize` (`loop.Session.summarize`). The summarizer's requests are logged as request 0
       (`request.sent` and `usage`), and their tokens count toward the budgets and the usage table. Re-retrieval behind
       `[run] summary_retrieve` (share `summary_retrieve_share`, default 10% of the window; coordinator, 2026-11-09,
       logged for the owner): the summary's open threads are searched through ken and the hits end the summary message.
       The E1 screen of summarize and re-retrieval is registered (`docs/measurements/e1-summarize-screen-registration-2026-11-16.md`); the P1 screen (the full E1 run and the P1 rule, cut to 20 tasks and about two hours on 2026-11-18, Amendment 1) is registered in `docs/measurements/e1-full-run-p1-rule-registration-2026-11-16.md`. No run is queued.
   - **Subagents (2026-11-09):** the `task` tool behind `[run] subagents`, off by default (coordinator's decisions,
     logged for the owner): the child is its own stored session with `SessionCreated.Parent`, in plan mode, read-only,
     depth 1, under `[run] subagent_*` (half the per-turn budget); its tokens count toward the parent's budgets through
     `ToolFinished.Tokens`; a halt of the parent cancels it.
   - **The usage table, CLI form (2026-11-08):** `tack usage [-since 7d|DATE|all] [-utc]` sums the logs' `usage` events
     by day and model server (`internal/usage`). Reuse and prefill time are summed only over requests whose server reported
     them, and shown as "—" when none did. It reads the logs each time.
   - **The usage table over the daemon (2026-11-09):** the daemon answers `usage/summary {since, utc}` with the same
     table (`internal/usage.FromStore`), and `tack usage` asks a running daemon, without starting one. It reads the logs
     itself when none runs, or when the daemon predates the method (method not found); there is no protocol version
     bump.
   - **The usage index (2026-11-09):** `index.db` (SQLite through `modernc.org/sqlite` v1.61.1, the version ken v1.13.0
     already brings into tack's module graph; the owner approved the dependency) keeps one row per usage event and how
     far each log was read (`internal/usage.Cache`). A table catches each log up from there (`store.ScanFrom`), so a
     line is read once, whichever process wrote it. Days are counted at query time, in any zone. A log that no longer
     matches what was read is read again; a deleted session leaves the table; deleting `index.db` loses nothing. The
     daemon answers `usage/summary` from it, and so does `tack usage` with no daemon running. `tack reindex` (DESIGN
     §6.2) is not built: deleting the file does the same.
7. **The OpenAI-compatible adapter**, with cassettes against goinfer's `/v1/chat/completions`; then `find_related` and
   `recently_changed`.
   - **The adapter built (2026-11-09)** as `kind = "openai-remote"` (`internal/server/openai`), tested against
     hand-written wire fixtures; the cassettes recorded against goinfer's endpoint are a recipe to the coordinator.
   - **`recently_changed` built (2026-11-08)**, opt-in with `[run] recently_changed` and not an E1 arm setting. It reads
     the repository with go-git (a P1 dependency, pure Go), in tack's own process, and runs no git program: a repository's
     config names programs the git binary would run (filters, fsmonitor, textconv, gpg, remote helpers for a lazy fetch,
     submodules' own), and denying them by name kept missing ways in (`internal/tools/recent.go`). Costs: a file under a
     filter can show as modified, a rename shows as a delete and an add, and a partial clone's missing object is an
     error, not a fetch.
   - **`find_related` built (2026-11-09)**, opt-in with `[run] find_related` and not an E1 arm setting: the k chunks (5 by
     default, at most 10) nearest in meaning to the chunk at path:line, that chunk left out, from ken's in-process
     `Workspace.FindRelated`. It is listed only when ken runs in semantic or hybrid mode, since a bm25 index has no
     vectors (`internal/tools/related.go`, `kensearch.Searcher.Relates`). It adds 62 tokens to the largest fixed
     prompt: 1,316 of 3,276.
8. **TUI**, then the full E1 run. P1's exit is the owner's week of real use and the P1 screen (which rules out a gap over about 29 points; not a competence claim at 14).

**Decisions:**

- **`recently_changed` is implemented in tack, not ken.** It runs git directly (exec, never a shell) and returns recent
  commits (`git log`) and uncommitted changes (`git status`). ken's change events (K3) can feed it in P2.
- **`web_fetch` moves to P5** with the per-domain network proxy (DESIGN §16, §6.5, §6.6). P1's sandbox denies the
  network outright.
- **G2 and G6 briefs went to goinfer** in this order: its tool-call parsing fix first (the pilot and E1 wait on it),
  then G2, then G6 (`docs/briefs/goinfer-g2-fit-json.md`, `docs/briefs/goinfer-g6-night-queue-stops-tack-server.md`).
  Until each lands, tack keeps a workaround:
  - **G2:** P0's admission — a pressure check before the load, goinfer's own refusal, and the decode-path check after
    it.
    - **G2 stage 1 landed** (goinfer main `5851bdef`, route `945e889a`, 2026-10-17). It adds `POST /admin/models/fit`
      on the admin socket.
      - **Request:** the load's own body (`path`, `quant`, `lora`).
      - **Answer:** what the load would do under the server's own flags, with no loading:
        - `fits` (true, false or null, with `unknown` saying why), `decline` (the load's refusal, verbatim) and
          `retry`;
        - `guard`, `ctx`, `need_bytes`, `budget_bytes` and `available_bytes`;
        - `decode_path`.
      - **Measured by goinfer:** on the Mac, 18 of 29 models answer `fits: null` (the `.giw` is not built yet); on
        nobara, 91 of 118. `decode_path` is `unknown` on every model on both boxes.
      - **Step 4 therefore:** asks `fit` before a load; refuses on `fits: false` with `decline`; treats null as "load
        to find out"; and keeps the decode-path check after the load.
      - **Built in step 4** (`internal/models/supervisor.go:checkFit`, `load`), for tack's own sessions
        (`ChildConfig.Admission`; measurement leaves it off, since a fallback is what an arm records).
        - A `fits: false` that goinfer's load would retry (`retry`, weight streaming) still loads.
        - A decode path `fit` already knows, off the one the flags ask for, is refused before the load; a banner off it
          after the load is unloaded and refused.
      - **Not settled by `fit`:** on Metal the served context can differ from the `ctx` that `fit` priced, so the
        banner remains the authority.
      - **Stage 2,** after G6, settles the decode path and the Metal or CUDA residency before the load.
    - **G2 stage 2 landed for Metal** (goinfer main `1d09c2e7`, 2026-10-17).
      - For a `.giw` on Metal, `fit` now answers `decode_path` without loading: resident, with `resident_ctx`, or CPU
        with the load's exact decline text.
      - Still `unknown`: CUDA and WebGPU, a `.gguf` on a GPU backend, and Metal int8. A decline inside the build or
        its self-test is not foreseen, so the post-load check stays.
      - **tack's answer for CUDA (nobara): "unknown, load to find out" is enough through P1–P3.**
        - nobara serves a few fixed configurations, each fit-checked by day.
        - The post-load decode-path check stays whatever `fit` says.
        - A wrong guess costs one load, about 15 s on the 7B, and is caught.
      - **It would be needed** once tack picks a model or window on nobara for the user: P4's model picker, or
        choosing the largest window that stays on the GPU.
        - Then a load that fits host memory but not the card falls back to the CPU. Seed-Coder-8B at 32768 did on
          2026-10-17: "needs 4.29 GB of KV … but only 3.21 GB is free on the device".
        - Today the only way to find the window that fits is to load and retry.
        - tack would ask goinfer then for CUDA's VRAM pricing in `fit`. The numbers are goinfer's own, from its
          build's check, never tack's arithmetic.
  - **G6** is now a safety net (owner, 2026-10-17). nobara's tack-facing server is on demand and never starts while
    the timing lock is held, so the night queue only stops one that is still running when it starts. No bedtime
    routine: until step 4, nothing runs on nobara by day.

## Tool paths: say they are relative to the repository root, and make errors say what to do instead (owner, 2026-10-17)

**What happened.** The Mac's night recording `tack-cassette-run-ken-7b` (2026-10-16) ran Qwen2.5-7B-Instruct on Metal.
Its first two calls were `grep` with `"path":"ken"`, the repository's name from the user message's `Repository: ken`
line. Both errored with the raw OS error, which names a host path:

    error: ken: lstat /Users/…/cmd/tack/testdata/ken/ken: no such file or directory

The model never learned from it. It went on to a wrong answer, that `applyTokenBudget` is not defined in
`mcp/token_budget.go`. Evidence: `~/tack-runs/cassettes/run-ken-7b.attempt1.json` and the night log
`~/goinfer-logs/night/runs/2026-10-16/tack-cassette-run-ken-7b.log`.

**The cause in the code.** As of `5a1e79b`:

- `grep`'s `path` is described only as "directory or file", and `read`'s `path` has no description. Nothing says
  paths are relative to the workspace root (`internal/tools/fs.go`).
- `Workspace.Resolve` returns `filepath.EvalSymlinks`'s error unchanged (`internal/tools/tools.go:Resolve`).

**For P1:**

- **Descriptions.** Every tool's path parameter says paths are relative to the repository root, and that `.` is all
  of it.
- **Errors say what to do instead.** For example: "no such path 'ken'; paths are relative to the repo root, use '.'
  for all of it". Name the path as the model gave it, not the host's absolute path. Small models learn from error text.
- **Budget.** Both changes cost fixed-prompt tokens or tool-result tokens. The descriptions must fit
  `FixedPromptBudget` and are re-counted by `TestFixedPromptBudget`.
- **Test.** A tier-0 test sends a missing relative path to each path-taking tool and asserts the error carries the
  guidance and no absolute host path.

## The Q&A cassette recording is paused (owner, 2026-10-18)

The recording `tack-cassette-run-ken-7b` (`tools/recordrun`) has used all three of its attempts and failed every
time. It is paused. The fact "it returns the approximate token total of the kept results" stays required. Revisit it
after A1, possibly with tack's forced-call loop on the Q&A run.

**The finding:**

- All three attempts answered after a single `grep`, and none read the file. These are d940493's attempts 1 and 2 and
  001b5ca's attempt 1, in `~/tack-runs/cassettes/run-ken-7b-*.attempt*.json`.
- Their grep lines showed the doc comment's first line, `mcp/token_budget.go:64`, the signature, `:70`, and a call
  site, `:95`. Attempt 2 saw only the signature.
- The sentence the check needs is on lines 67–68, one `read` away. All three answers listed `approxTotal` without
  saying what it is. Attempt 2 described it wrongly, as "an approximation of the total number of results".
- The run had no ken search, only `read`, `glob` and `grep`, so nothing in what the model saw was cut short.
- The recording of 2026-10-16 did read the file (`run-ken-7b.attempt1.json`), making six calls. It failed for the
  path reason in the section above.

## Step 2's shell slice: what it does, and what is open (2026-10-17)

- **What it does.** `bash` runs each command line in `tack shell`, a child process in its own process group, so a
  timeout or cancel kills everything it started (`internal/shell`). The child checks every program the interpreter
  executes, and every file a redirection opens, at the moment it happens:
  - a program approval did not see stops the whole command, unless a rule covers it **and** commands run inside the
    sandbox;
  - so does a run-program flag (`go test -exec`) approval did not see literally;
  - so does a redirection that writes outside the repository, or reads the secrets deny-list.
  The redirection check covers the shell's own redirections only; where programs write is the sandbox's to enforce
  (step 2c).
- **Open: "stops and asks."** DESIGN §6.6 says a command whose expansion differs from what was approved stops and
  asks. This slice stops, and the result says what appeared and why. Asking in the middle of a command needs the
  child to call back to the daemon and wait for the answer, and is left for later in step 2. Until then the model or
  the user re-issues the command with the program written out, which approval then sees.
- **Not wired in yet.** `tack run` keeps the read-only tool set. `edit`, `write` and `bash` reach a session with the
  daemon (step 4), where the permission engine and an approver exist.

## Step 2's sandbox slice (2026-10-17)

- **What it does.** `internal/sandbox` (macOS) builds a Seatbelt profile from `(deny default)` in named sections. It
  allows reading the file system and running programs. It allows writing only the workspace, the session's temp
  directory and tack's own Go cache. It denies:
  - `open`, `launchctl`, `osascript` and LaunchServices;
  - mounting;
  - all network;
  - tack's own files;
  - workspace files that would run later outside the sandbox (git hooks and config, `.claude/`, `.tack/`, `.vscode/`,
    `.mcp.json`) and shell startup files;
  - the secrets deny-list.

  `shell.Session.Wrap` runs `tack shell` inside it, and a session refuses to run if the engine's `Sandboxed` and the
  shell's sandbox disagree.
- **Escape tests** (build tag `sandboxtest`; CI's macOS job, and `touched` when `sandbox-exec` can start). Each escape
  gets out with no sandbox, is stopped by the profile, and gets out again with only its own section removed, so each
  section is shown to be what stops its escape. Network denial is among them. A shell test runs the real child under
  the real profile: a program writing outside the workspace is refused by the kernel. Skipping the wrap let it write.
  - The macOS job runs only on a manual dispatch or a tag. Its first run was dispatch `40962188012` on main
    `4f31811` (2026-10-29), and it was green: 47 passed, 0 skipped, 0 failed.
- **Detaching: closed in step 2d** (below). A program can call `setsid()` and leave the process group; it stays
  inside the sandbox, and halt finds it there.
- **Not wired in yet.** The daemon (step 4) sets `Engine.Sandboxed` and `Session.Wrap` together on macOS. On a
  platform without a sandbox, the engine fails closed.

## Step 2d: redaction, budgets and halt (2026-10-17)

- **Redaction.** `perms.Redact` replaces well-known credential formats in every tool result before the model, the log
  or the blob store sees it; `tool.finished` names the kinds it replaced.
- **Budgets** (`loop.Budget`, `config.toml` `[run]`). Per turn: requests, wall time, tool calls, tokens, failed calls in
  a row. Per session: tokens and tool calls. Tokens are what the server computed, prefilled plus output. A limit of zero
  is refused, not read as "no limit". The defaults are proposals (DESIGN §6.3).
  - **Done in step 4:** a session reopened from its log rebuilds its counts from the log: `request.sent`, `usage`, and
    the tool calls that ran (`internal/loop/rebuild.go:Resume`).
  - **Open:** "asks the user" is only the stop for now; raising a budget mid-session comes with the TUI (step 8).
- **Halt.** `tack halt` writes the HALT file, which a running `tack run` (and later the daemon) watches every 250 ms.
  Every running turn is cancelled, records `daemon.halted` and ends with stop reason `halted`; new prompts get
  `CodeHalted` until `tack resume`. `tack run` exits 5 when halted.
- **Finding what a command detached.** Every sandbox profile allows `mach-lookup` of two names under `dev.tack.mark.`
  and denies the rest of that prefix: the session's mark and the command's, each random (`sandbox.NewMark`); nothing
  is shared between sessions. `sandbox_check` (libsystem, reached through purego) asks the kernel what a process's
  profile decides for a name. A process carries a mark when its profile allows the mark and denies a control name
  under the same prefix; the control check keeps a sandbox that allows every lookup from matching.
- **A sweep cannot kill outside its session, even with a bug in the mark check** (owner, 2026-10-17). `sandbox.Plan`
  selects a process only if it carries the mark **and** started at or after the target's start: the session's start
  for a halt, the command's for a cancel. It refuses, killing nothing, when a process carrying the mark started
  earlier, or when more than `sandbox.MaxSweep` (32) are selected. A refusal is recorded as `daemon.halt_refused` with
  the list (`core.Halt`) and printed by `tack halt`. `tack halt -dry-run` lists each session's selection and changes
  nothing.
  - Sessions register their targets under the state directory's `sweep/` (`halt.Register`), so that `tack halt` can
    sweep a session whose host has gone. Sandboxed commands cannot write there.
  - **Tests assert on lists and never signal** (the break-it-first runs too):
    - `TestStartTimeAloneKeepsPreexistingProcessesOut` runs `Plan` over the real process table with the mark check
      replaced by "everything carries it". It selects none of the running processes, and the plan is refused.
    - `TestPlanSanityLimit` and `TestPlanRefusesAMarkedOlderProcess` cover the two refusals.
    - Each went red when its condition was removed from `Plan`.
  - `sandbox_check` is variadic, and on darwin/arm64 a variadic argument goes on the stack: the call pads five
    registers so purego places the name in the first stack slot. Other architectures are refused.
  - **Measured on macOS 26 (M1 Pro), 2026-10-17:**
    - `(deny syscall-unix (syscall-number SYS_setsid))` does make `setsid()` fail with EPERM.
    - `posix_spawn` with `POSIX_SPAWN_SETSID` still starts a child in a new session. So denying the syscall is not a
      boundary, and the profile does not deny it.
  - **Escape tests** (`sandboxtest`):
    - `TestDetachedProcessesAreSwept`: a process that calls `setsid()` or `setpgid()`, clears its environment and
      closes its files survives a process-group kill with no sandbox and inside the profile alike. The sweep kills it;
      with section `mark` removed, the sweep cannot find it.
    - `TestSweepRefusesAProcessOlderThanItsTarget`: a real marked process older than the target is listed and left
      running.
    - `TestSweepTouchesNothingElse`: a sweep spares unsandboxed processes and other sessions.
    - `TestCancelReachesDetachedProcesses`: the same escape through the real shell child.
- **Open:** `daemon.resumed` waits for the daemon; until then no session is running to record it in.

## Step 4: nobara on demand, as built (2026-11-08; the shape is a proposal awaiting the owner)

- **Why a tack process on nobara.** goinfer-serve takes no socket from systemd, has no idle exit, and does not check
  the timing lock. If systemd started it directly, tack could not tell "busy" from "down", and the idle timeout could
  not be a `config.toml` setting. So the socket unit starts `tack serve` instead (`internal/serve`,
  `deploy/nobara/`). It does three things:
  - It checks goinfer's timing lock before it starts anything, and answers busy, naming the holder.
  - It runs goinfer-serve as a supervised child on loopback, with admission, and proxies to it under the child's own
    key.
  - It unloads and exits after `[serve] idle_unload` (15 minutes by default). systemd keeps the socket.
- **The fallback** is `tack serve -detach` over ssh. It exits 75 while the lock is held. The Mac runs it as the
  `start` argv of the remote server, never through a local shell.
- **The Mac side** is `models.OnDemand` (`on_demand = true` on a `goinfer-remote`). It asks `/tack/status`, starts an
  idle server, and waits while it loads, telling the turn's subscribers through the live `model.status` event. tack
  run prints "loading model on nobara", and `internal/tui.Status` shows it in the status line. A busy box is a
  `BusyError` that names the holder and offers this machine's own servers (`tack run --server mac`).
- **Not done here:**
  - installing the units on nobara;
  - changing the night queue's hook to stop the socket as well. Its README says why: night.py holds the lock per job.
- **Moving a session to nobara under memory pressure** (owner, 2026-11-08 18:23; DESIGN §8.1). A `goinfer-child` may
  name a `fallback`, another machine's server, in `config.toml`. Turns then go through `models.Fallback`:
  - While this machine's memory pressure is normal, a turn starts on the child.
  - At warning or worse, it starts on the fallback, and subscribers hear a live `model.status` "moved". At warning
    no new job starts on the Mac's model; at critical the child's tick has already unloaded it.
  - Back at normal, turns return to the child.
  - A move costs the turn the cached prefix of the server it left.
  - A move happens only at a turn's start. A turn the critical unload cuts off ends in error, and the next turn
    moves.
  - A fallback that cannot serve (busy, down) is the turn's error. The turn never goes back to the model the
    pressure keeps it off.
  - A busy fallback's error under pressure offers no `--server mac`: the pressure keeps the turn off that model.
  - The window a session is fitted to is the smaller of the two servers' windows, as far as they are known
    (`models.Fallback.Window`), because a session sizes its budget once, when it is made. A session made before nobara
    has served is sized for this machine's window alone, so a move to a smaller nobara window can still overflow that
    session's fixed parts. Asking nobara's window at session creation would start nobara, which a session that never
    moves should not do.
- **The timing lock is re-checked while the model is loaded** (G6; the owner chose option 1, 2026-11-09). Once the model
  was ready, `tack serve` used to check the lock only on a start, so a timed run started by hand on nobara would run
  beside the loaded model on the same GPU, and its measurement would be void. Now `tack serve` re-checks the lock
  (`internal/serve.Front.yield`) on every request and on its idle tick, as a start does. While the lock is held:
  - a loading or loaded model is stopped, child and all;
  - `/tack/status` and `/tack/start` answer busy, naming the holder;
  - model requests are refused with 503.
  A later start re-checks, and loads again once the lock is free. The night queue's hook should still stop
  `tack-serve.socket` and `tack-serve.service` for the whole queue (`deploy/nobara/README.md`); that change on nobara
  is for goinfer's process, once the units are installed.
