# Proposal: an interactive profile for TUI and daemon sessions

<!-- citations-at: fadadb9 -->

Status: **items 1, 2 and 4 decided yes** (Francis, 2026-12-01; the coordinator relayed item 2's yes at the request for the replay); see "Decisions" at the end. Item 3 is not decided. Read at tack main `fadadb9`.

## 0. The question and the recommendation

`bundle-v1` (the default profile, `internal/config/config.go:Profiles`) is seven loop settings measured on one-turn eval
tasks. A conversation is not a one-turn task: each turn starts from the history of the turns before it. Two sessions
tried by hand on 2026-11-30 show what that does to a 16k and a 32k window (section 1).

The question: should TUI and daemon sessions run a different profile, `interactive-v1`, that adds the three context
settings tack already has (`lean_results`, `mask_observations`, `summarize`), and how far should that go without a
measurement?

**Recommendation (section 6):** add `interactive-v1` as a named profile that the owner turns on in his own `config.toml`.
Do not make it the default for anyone, and do not put it in any eval arm. Run a no-model replay of the two logged
sessions before any step toward a default. The window is the server's, not the profile's: keep nobara at 32,768 for
interactive use and say so in `tack doctor`.

## 1. What happened

Two interactive sessions, both in plan mode on a checkout of ken, are in the Mac's session store
(`~/Library/Application Support/tack/sessions/`). Times are local (the logs are UTC). Counts are from each session's
`events.jsonl`: `usage` events for tokens and wall time, `tool.finished` results for what was cut.

**Counting:** a request is one model request. Requests are numbered as the log numbers them, across the whole session
(request 22 is the 22nd the session sent), and "N requests" counts requests. A tool result is counted separately: one
request can carry several tool calls, so a turn can have more tool results than requests.

| | session `s_01M8QVM5RJTFMWQ6F6GJSF4F0D` | session `s_01M8QXJ04V86H4P63CJF7YZYPG` |
|---|---|---|
| started | 2026-11-30 19:50, window 16,384 | 2026-11-30 20:24, window 32,768 |
| turn 1 | requests 1–2 (2 requests) with 3 tool results, three file reads of about 40 KB, took the prompt from 845 to 13,562 tokens; ended normally | requests 1–21 (21 requests) with 20 tool results; prompt 857 to a peak of 25,442 at request 21, its last, a 922-token report that took **88 s**; ended normally |
| turn 2 starts at | **14,206 of 16,384** (87%) | **26,304 of 32,768** (80%) |
| turn 2, first request | request 3: 14,206 tokens prefilled, none reused: **121 s** | request 22: 26,304 tokens prefilled, none reused: **345 s** |
| turn 2, the rest | requests 4–17 (14 more), prompt to 16,098; the turn's 15 requests carried 23 tool results, 19 of them "not shown" notes; stopped `window_full` | requests 23–49 (27 more), prompt 27,599 to 32,715; requests 26–49 (24, from 30,191 tokens, 92%) each carried one tool result, and 18 of those 24 results were "not shown"; stopped `window_full` |
| turn 3 | the word "exit" went to the model as a message (fixed in #255): 16,339 tokens, 45 s | none |

- **A "not shown" result** is `fit_window` doing its job near the end of the window: "window nearly full: this output
  (4173 bytes, 95 lines) is not shown. Finish up". After the first one, the model kept asking for reads it was not
  given. In the second session's turn 2, requests 26–49 each carried one tool result, and 18 of those 24 results were not shown.
- **Neither turn 2 could have edited.** Both sessions were in plan mode (`[session] mode` unset means plan), and the
  second turn was a request to fix something.
- **The settings the owner meant to have on were not on.** At 20:20 the owner's config gained `lean_results`,
  `mask_observations` and `summarize`, but the daemon had started at 19:50 and kept the config it read then. Neither
  session had a `compaction` event. So these two logs show `bundle-v1` alone, not the extras (the daemon was restarted
  at about 20:58; the notes of that evening record it).
- **Per-request time:** in the second session's turn 1 the slowest request was its last, request 21: 88 s, at 25.4k with
  3,001 tokens prefilled and 922 written. Turn 2's first request, the cold prefill, took 345 s, slower than any request
  before it. After a cold start, requests that reused the cache took 3 to 8 s.
- **Why turn 2's first request reused nothing is not read here.** Both turns began after a gap of about 6 and 9 minutes.
  goinfer's log on nobara would show whether the cache slot was replaced or the server restarted.

## 2. Why bundle-v1 does not cover it

`bundle-v1` is `fit_window`, `stop_repeats`, `result_notes`, `instructions_head`, `refuse_duplicate_edits`, `verify_done`
and `edit_tolerances`. Its evidence is a pass rate on tasks that start from an empty history and end in one turn
(`e1-calibration-c6-powered-2026-10-31.md`: 9 of 168 without it, 26 of 168 with it, Qwen3-8B at 16k).

Of its seven settings, only `fit_window` acts on the window, and it acts by cutting a result to what room is left. It
never frees room that earlier turns used. In a conversation that is the failure above: the history stays, each turn
starts closer to the limit, and the only thing left to cut is the new turn's results.

## 3. The proposed profile

`interactive-v1` is `bundle-v1` plus three settings that already exist and are off by default:

| setting | what it does (DESIGN §7) | measured on |
|---|---|---|
| `lean_results` | cuts a whole-file read at 80 lines and `grep` at 30 matches, each with a narrowing hint | C10, one-turn tasks |
| `mask_observations` | at 75% of the window, rewrites older reads and old command output to one-line stubs | C9, one-turn tasks |
| `summarize` | at 75% of the window, replaces the oldest turns with a summary written by the same model's thinking-off alias | C12, one-turn tasks |

- **The window is not a profile setting.** tack takes the window the server reports (`Source.Window()`), and for
  nobara that is `-ctx` on its `goinfer-serve`. "A larger window when the server allows" therefore means a server
  setting. Nobara was moved to 32,768 for the owner's trial on 2026-11-30 (a backup of its config is kept); a supervised
  child on the Mac takes `ctx` from the server's entry in `config.toml`. What the profile can do is leave the choice to
  the server and have `tack doctor` print the window each configured server reports (a line to add to the doctor item in
  `docs/tasks/task-design-review-build-2026-11.md`).
- **A larger window has a price,** measured on one-turn tasks (`e1-calibration-c8-qwen36-2026-10-30.md`, "16k against
  32k"): task 1's median run took 167 s at 16k and 593 s at 32k, on three tasks and nine runs a window. The sessions
  above show the same shape: a 26k prefill from cold took 345 s.
- **What it does not do:** it adds no tool, changes no prompt text outside what those three settings change, and does not
  touch permissions, the sandbox or the mode.

## 4. What is measured and what is not

Measured, all on the 35B at 16k, on the 12 one-turn calibration tasks, 36 runs an arm, none adopted:

| setting | result | window-full stops | record |
|---|---|---|---|
| `mask_observations` | d = −1, not shown | A 7, B 12 (more, not fewer) | `e1-calibration-c9-screens-2026-11-01.md` |
| `lean_results` | d = +2, parked (+4, parked, over the two screens read together) | 13 and 13 | `e1-calibration-c10-lean-2026-11-01.md` |
| `summarize` | d = +1, not shown | A 11, B 0 | `e1-calibration-c12-2026-11-30.md` |

- **`summarize` costs time:** B's median run was 986 s against A's 191 s, 10 of its 36 runs hit the 30-minute cap, and
  its median first token was 6.8 s against 2.5 s (same record).
- **A larger window:** the 35B passed 12 of 36 at 16k and 13 of 36 at 32k (C8).

Not measured, and what the decision turns on:
- Any multi-turn behavior. No screen has a second turn, so none could show what these settings do when history
  accumulates, which is what they were built for. The one-turn results say only that they did not raise pass rates there.
- Whether a summary keeps what the owner asked in turn 1, or whether masking hides a result he then wants to cite.
- The cost to a person waiting: the cold-cache prefill after a compaction, in the interactive case.
- What the three settings would have done in the two sessions above. That one is cheap to answer without a model
  (section 6, step 2).

## 5. How it stays out of every eval arm

- **A new name, no change to an old one.** `interactive-v1` is a new key in `config.Profiles`. `bundle-v1` and `none` keep
  their lists, so a config that names either resolves as before.
- **The runners pin their profile.** The eval and pilot runners write `profile = "none"` and then the settings an arm
  names (`internal/eval/pilot/tack.go:TackConfig`). Nothing there can resolve to `interactive-v1` unless a registered arm
  names it, and none does.
- **The default does not move.** A config with no profile still gets `bundle-v1` (`config.DefaultProfile`).
- **Tests:** a test that no runner, replay tool or cassette config emits `interactive-v1`, and that the registered arms'
  resolved `[run]` is unchanged (the profile change's own test, extended by one row). If a screen ever uses it, it is
  registered as an arm by its explicit list of settings, as `bundle-v1` was.
- **Not an eval arm setting,** like `preflight` and `tack fix`: the settings in it remain separately screenable.

## 6. The decision for Francis

1. **Add `interactive-v1`** (the seven plus the three), selectable with `[run] profile = "interactive-v1"`, default
   unchanged. *Recommended.* This is ordinary engineering: it moves no default and no measured arm, so no registration.
   The owner sets one line in his own `config.toml` and gets what he set by hand on 2026-11-30.
2. **Before any default for TUI and daemon sessions, replay the two logged sessions with no model.** The tool is
   `tools/replaycontext`'s pattern: feed each session's recorded requests and results through `lean_results`, masking and
   the summarizer's trigger, and report the prompt size per request and where `window_full` would have come. It answers
   "would it have helped in these two" in minutes. *Recommended.* It settles nothing about quality.
   **Attempted 2026-12-01; the replay did not validate, so it gives no answer**
   (`docs/measurements/e1-interactive-replay-2026-12-01.md`, `tools/replayinteractive`). An earlier version of that record
   reported that the profile's settings kept every request under 90% of the window; that reading is withdrawn, because it
   rested on a defect in the tool's prompt fit. With the defect fixed, arm A does not reproduce either log's turn endings, so
   by the replay's own registered check no arm B row is read. The log does not hold each request's wire bytes, which the
   replay needs; recording them in `request.sent` (#277) and replaying newer sessions would make the question answerable.
   `tools/drivesessions` records such sessions from scripted conversations, so none waits on the owner's time. Nothing is
   said about quality or time in any case.

3. **A measured interactive screen is a separate decision.** It would be multi-turn (for example three scripted turns on
   a calibration task) and would need a registration, since a default is what it would decide. Not recommended until
   step 2 says the mechanism fires.
4. **The window:** keep nobara at 32,768 for interactive sessions and have `tack doctor` print each server's window;
   do not encode it in a profile. *Recommended.* The alternative is 16,384 with `interactive-v1`, which the second
   session's second turn (starting at 80% of 32k) suggests would leave no room for a second question.

Two related findings are not part of this decision and are listed so they are not lost:
- **The daemon does not notice a changed `config.toml`.** The extras never applied in either session. A profile makes this
  easier to miss, because the file says one thing and the running daemon another. `tack doctor` (or the TUI's status
  line) should say which profile is applied and how old the config the daemon holds is.
- **Plan mode is the default when `[session] mode` is unset,** so a first request to fix something cannot succeed. That is
  a product decision about the default mode, not this proposal's.

## Decisions

| item | decision | built in |
|---|---|---|
| 1. Add `interactive-v1` | **yes** (Francis, 2026-12-01 08:17). Default unchanged (`bundle-v1`); in no eval arm. | `internal/config/config.go:Profiles`; DESIGN §6.3 "Profiles" |
| 2. A no-model replay of the two sessions | **yes** (Francis, 2026-12-01); **attempted, no answer** | `tools/replayinteractive`; the record `docs/measurements/e1-interactive-replay-2026-12-01.md` (validity failed) |
| 3. A measured interactive screen | not decided | — |
| 4. Keep the window the server's; `tack doctor` prints each server's window | **yes** (Francis, 2026-12-01 08:17) | `tack doctor` (its own pull request) |
| 5. Longer replies: `max_tokens = 4096`, `fit_reply_tokens = 2048` | **yes** (Francis, 2026-12-07), after one live answer of 20 hit 2,048 (`docs/measurements/e1-interactive-live-2026-12-07.md`) | `internal/config/config.go:ProfileNumbers` |
| 6. Make `interactive-v1` the daemon's default; `tack run` and `tack fix` keep `bundle-v1` | **yes** (Francis, 2026-12-07), without a registered screen (ADR-013) | `internal/config/config.go:SessionProfile`; `cmd/tack/daemon.go:daemonConfig` |
