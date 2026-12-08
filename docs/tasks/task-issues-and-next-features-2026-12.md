# Task: open issues, then the next features (2026-12)

> **Status 2026-12-03: open.** From the audit and execution plan Francis brought to the session on 2026-12-03, saved here
> at Francis's request and corrected against tack main `bdfafc9`. "Checked" below means read or run on 2026-12-03 at that commit;
> the rest is the audit's word.

## 0. Where things stand

| plan or item | status | checked? |
|---|---|---|
| `task-design-review-build-2026-11.md` (tracks H, P, D) | done, #227 to #250 | no |
| `proposal-interactive-profile-2026-12.md` | items 1 and 4 done (#264, #265); stale-config notice (#256) and `request.sent` wire bytes (#277) done; item 2 waits for a new interactive log (§3) | no |
| #158 | closed; fixed in `e306319` | yes |
| #279, #269, #236, #214 | open | yes |
| `proposal-keyboard-nav-2026-12-01.md` | unbuilt; its six decisions are made (§2) | yes |
| `proposal-statements-and-sources-2026-12-01.md` | unbuilt; its five decisions are made (§3) | yes |

## 1. Issues: one pull request each

Each starts from `origin/main` in its own worktree. CLAUDE.md's rules hold: red-first, `go run ./tools/touched` and
`go run ./tools/lint` before a push, and no auto-merge on product code without the owner's yes.

### T-B, #214: the shell child crashes when a command runs two programs at once (built: #280)

**This is a product bug, not a CI flake.** `internal/shell/shell.go:checker.exec` counts runs in the map `ck.runs` without
taking `ck.mu`. The interpreter calls it from one goroutine per background job and pipeline stage, so `sleep 30 & sleep 30`
can end the child with Go's `fatal error: concurrent map writes`, which is exit status 2 and no reply.

- **Evidence (Mac, 2026-12-03):** 40 background `sleep 0` and one in the foreground, 60 runs: 36 crashed with the issue's
  exact error, and the trace names the `ck.runs[text]++` line. Built with `-race`, 60 of 60 report the race.
- **Why CI's race run missed it:** the race is in the child. Its report goes to the command's output, and `Session.Run`
  does not read the child's exit status once a reply has arrived.
- **Fix:** take the count and the increment under the lock, as one step, so two runs of the same text cannot both be
  counted as the first (`perms.Approval.CoversAt`). `ck.stopped` is written by the same goroutines and read by `run`;
  it needs the lock too.
- **The output is not lost in `Run`,** which returns it beside the error; the test drops it. Put the crash's own line in the
  error, so that any later failure of this kind says why.
- **Test:** many programs at once, with the child's output checked for a race report.

### T-A1, #279: three tests from #276's review

In `internal/serve/serve_test.go` and `internal/eval/timinglock_test.go` (the audit named only the first package).

1. `TestAStaleCrashLeavesANewLoadHeld`: `internal/serve/serve.go:Front.crashed` has two guards, `gen != f.loadGen` and
   `f.proxy != p`, and the test passes with either removed. Give each a case that fails without it, shown by removing it.
2. `TestTheFrontAnswersDuringALoad`: channels in place of the 500 ms bounds; helper goroutines return errors to the test
   goroutine and never call `t.Fatalf`.
3. `TestASharedHoldWritesTheRecordTimingLockPyReads`: parse `start` as `datetime.fromisoformat` would, not by length.

### T-A2, #269: `TestProbeLoad` depends on the Mac's memory pressure

`internal/models/probe.go:probeChild` builds its supervisor without a pressure reader, so it uses the machine's.
`ChildConfig` already has a `Pressure` field that other tests set. Let `Probe`'s caller supply the reader, with the
machine's as the default and no package global, and add a test that a warning still refuses the load.

### T-A3, #236: `TestCancelReachesDetachedProcesses` counts exactly one

`internal/shell/sandbox_test.go`: parse the count from `r.Stopped` and require at least 1. Keep the check that the planted
pid is gone. The cause of the second process is the issue's guess, not established.

**Conflicts:** T-B and T-A3 are both in `internal/shell`, in different files. The others share nothing.

## 2. Keyboard navigation (`proposal-keyboard-nav-2026-12-01.md`)

Decided by Francis, 2026-12-03 (§10 of the proposal):

| # | decision | choice |
|---|---|---|
| 1 | the palette's key | ⌘K |
| 2 | into the transcript, in the TUI | Tab |
| 3 | the wait before a question takes keys | **fixed, about 1 s** (the proposal and the audit said 400 ms) |
| 4 | ending a turn with Esc | one press, as built |
| 5 | approval letters in the app | only on a focused question |
| 6 | K1 | now, ahead of the rest |

- **Recorded** in the proposal and as ADR-009.
- **K1 (S), next:** the 1 s wait, in the TUI.
- **K0 (S), built:** the command table, `/help` from it, `/keys`, the `/` popup.
- **K2 (S), built:** `pending` on `session/list`; a protocol change, so its own pull request with Swift types and a fixture.
- **K3 (M):** transcript focus and keys. It waits for the folding transcript, so it cannot start beside K0 to K2.

K0 and K1 both change `internal/tui`, so they go one after the other.

## 3. Statements and sources, and what waits

- **`proposal-statements-and-sources-2026-12-01.md`:** decided 2026-12-03 (ADR-010), and its wording is in DESIGN §6.7.
  **M0** (S) ran: 3 of 30 vanished lines were lost, 2 of them to the summarizer's reply cap, since fixed
  (`docs/measurements/m0-summary-lines-2026-12-03.md`). Repeated on 2026-12-04 on logs made with the fix: 6 of 30 lost, so
  **S1** was built behind its setting (ADR-012). **M1** then ran, and its rule says drop
  (`docs/measurements/m1-summary-statements-2026-12-04.md`); the owner kept it as an
  opt-in, off by default (2026-12-04). Nothing more is planned for it.
- **Interactive replay (`proposal-interactive-profile-2026-12.md` item 2):** the old logs lacked exact wire bytes, which
  #277 now records. `tools/drivesessions` makes the sessions: it plays a person through the scripted conversations in
  its `suite-v1.txt`, in plan mode under `bundle-v1`, on a daemon of its own. Then `tools/replayinteractive`: its known defects
  are fixed, and it runs search and symbol on ken. It reports the log's own prompt for a
  request byte for byte the log's (owner, 2026-12-07), and on the first driven session its arm A then reproduces the log
  exactly: 39 of 39 requests, every result and every ending. **Read 2026-12-07**
  (`docs/measurements/e1-interactive-replay-2026-12-07.md`): on the three reproduced sessions `interactive-v1` never filled
  the window, at 16k or 32k; answers and time are not measured. **Run live 2026-12-07**
  (`docs/measurements/e1-interactive-live-2026-12-07.md`): 15 of 20 prompts answered against 8 under `bundle-v1`, none
  ending `window_full`, in 2 h 15 min against 68 min; the goinfer conversation ran out of time.

## 4. Order

1. T-B (#214), because it can end a real command.
2. T-A1, T-A2 and T-A3, in any order or at once.
3. M0 and K1 (both done), then K0 and K2.
