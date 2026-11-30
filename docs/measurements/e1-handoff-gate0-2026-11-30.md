# E1 handoff gate 0: the explore budget against the 35B's 16k runs (2026-11-30)

<!-- citations-at: 24b2074 -->

**Verdict: the gate missed twice, and under §2.4's rule the candidate stops before any build.** At the proposed 50%
budget, 61.3% of passing runs had applied their first edit before the handoff would fire; the gate is 80%. At the one
allowed move, 60%, the share is 75.5%. The failing-run side passed at both budgets (82.6% and 83.4% against 70%). The
instrument was corrected after the first read (below). Both readings are recorded and give the same figures. Because
the instrument changed, the verdict goes to the owner through the coordinator.

The gate is from `docs/design/proposal-design-review-2026-11-09.md` §2.4, as the owner adopted it on 2026-11-30: no
model, a replay over the existing runs, one move of the budget (to 40% or 60%) on a miss, and a second miss stops the
candidate. This is a no-model replay, so it has no pre-registration amendment of its own; the gate, its thresholds and
its stopping rule were fixed in §2.4 before this read.

## What was read

- **Runs:** every non-void run of Qwen3.6-35B-A3B `q4_k_m` at a served window of 16,384 in the C8 to C10 records. That
  is 396 runs (155 pass, 241 fail) under `~/tack-runs/e1/`: `c8-qwen36-2026-10-30/runs` and `runs16b`,
  `c9-screens-2026-10-31/s152` and `s153`, `c10-lean-2026-11-01/s161` and `s161b`, and `c10-cliff-2026-11-02/s162`. All
  arms are included: each is the bundle, with or without one screened lever. Every serve log shows `-ctx 16384`.
- **The tool:** `go run ./tools/replayhandoff -mirrors ~/tack-runs/e1/mirrors -budget B [-shell-edits=false]
  <results.jsonl...>`. The output and per-run dumps are in `~/tack-runs/e1/handoff-gate0-2026-11-30/`. The first
  reading is `replayhandoff-0.5.txt`, `replayhandoff-0.6.txt`, `runs-0.5.jsonl` and `runs-0.6.jsonl`. Its reproduction
  under `-shell-edits=false` is `replayhandoff-orig-*.txt`. The corrected reading is `replayhandoff-shell-*.txt` and
  `runs-shell-*.jsonl`. Every reading scored all 396 runs, with none missing and no task missing from
  `eval/e1/calibration.jsonl`.
- **Definitions** (`tools/replayhandoff/main.go`):
  - **Fires:** before request *i* is sent, when that request's prompt (the server's `usage.prompt`) is at the budget
    and no earlier request's results applied an edit. No fire came from a request with no reported prompt.
  - **Applied edit:** see the two readings below.
  - **Gold seen:** any line of `pilot.FixGold`'s symbol-widened gold in a tool result, as `replaycontext` scores it,
    counted before the fire or by the run's end when the handoff never fires.

## Two readings: the edit rule was corrected after the first

- **First reading** (about 14:35 PST): an applied edit was an `edit` or `write` call that finished ok. A passing run
  that changed a file only through the shell would have had no first edit and counted against the passing share. The
  coordinator's review of #228 raised this.
- **The corrected rule, fixed at 14:57 PST on 2026-11-30, before any re-read:** an applied file change by any tool
  counts as an edit. These runs predate checkpoints (DESIGN §6.8) and hold no per-call snapshot of the tree, so the
  shell record is the source. A `bash` call that finished ok or in error counts when its command, parsed with
  `mvdan.cc/sh`, writes a file in the workspace. That means:
  - a write redirect to any path outside `/dev` and `/tmp`, including a heredoc into a file;
  - `sed -i` or `perl -i`;
  - `tee` to a file;
  - `patch`, `cp`, `mv`, `rm`, `touch`, `truncate`, `ln`, `install`, or `dd of=`;
  - `git apply`, `am`, `checkout`, `restore`, `reset`, `stash`, `mv` or `rm`;
  - `gofmt -w` or `goimports -w`;
  - `go fix`, `go generate`, or `go mod tidy`, `edit` or `vendor`.

  A command that does not parse, or a target the replay cannot read, counts as a write. The code is
  `tools/replayhandoff/shell.go:shellWrites`.
- **Result: the two readings are identical, run by run.** Of the 1,304 shell commands in these runs, 6 write a file
  (all `sed -i` on `docs/flags.md`). All 6 are in one passing run (task 1, `s152` A-2), after that run's first `edit`
  at request 4. No run's first edit or fire point moved. No passing run lacks an applied edit under either rule.

## The read

| budget | tokens | passing runs edited before the budget (gate ≥ 80%) | failing runs that saw gold by then (gate ≥ 70%) | failing runs where it fires, gold seen before the fire |
|---|---|---|---|---|
| 50% | 8,192 | 95 of 155 = **61.3%** (miss) | 199 of 241 = 82.6% | 198 of 240 = 82.5% |
| 60% | 9,830 | 117 of 155 = **75.5%** (miss) | 201 of 241 = 83.4% | 199 of 239 = 83.3% |

Both readings give every figure in this table. 40% was not read. Lowering the budget can only fire earlier, so it
cannot raise the passing-run share.

**By task, at 60%:**

| task | passes | edited before the budget | fails | saw gold by the budget |
|---|---|---|---|---|
| 1 | 17 | 5 | 16 | 9 |
| 2 | 0 | 0 | 33 | 33 |
| 3 | 8 | 0 | 25 | 25 |
| 4 | 11 | 2 | 22 | 22 |
| 5 | 3 | 0 | 30 | 29 |
| 6 | 0 | 0 | 33 | 33 |
| 7 | 0 | 0 | 33 | 1 |
| 8 | 19 | 16 | 14 | 14 |
| 9 | 0 | 0 | 33 | 33 |
| 10 | 31 | 29 | 2 | 2 |
| 11 | 33 | 33 | 0 | 0 |
| 12 | 33 | 32 | 0 | 0 |

## What it says

- **The miss is concentrated on the tasks that decide screens.** On tasks 1, 3, 4 and 5, where passes move between
  arms (proposal §3), 7 of 39 passing runs edited before 60%. The share overall reaches 75.5% only because tasks 10 to
  12, which nearly always pass, edit early. A handoff at either budget would have interrupted most of the passes it
  exists to add to.
- **The 35B's passing runs edit late.** Across passing runs, the largest prompt before the first edit has a median of
  6,367 tokens. Its 75th percentile is 9,774, its 80th 12,189 and its 90th 14,122. A budget that leaves 80% of passes
  alone would sit near 74% of the window, where C12's summarizing already fires (75%). The early, enforced handoff
  of §2.1 does not exist at any budget this gate allows.
- **The other half holds.** Of the failing runs where the handoff would fire, 198 of 240 (82.5%) at 50% and 199 of 239
  (83.3%) at 60% had seen gold before it fired. Task 7 is the exception, with 1 of 33. So the findings could name the
  code. The problem is when the handoff fires, not what it would say.
- **What the replay cannot say.** An interrupted run is not a lost pass. A run handed off with the right findings
  might still pass, maybe sooner. The gate was set to keep the screen from paying that risk on the runs that already
  pass. It does not measure the risk.

## What follows

Under §2.4's rule the candidate stops here. Nothing is built, registered or run for it. Questions this record leaves
open are the owner's:

- a handoff keyed on something other than the prompt's size (for example a repeat-loop signal, or reads of gold
  followed by no edit for *k* requests), which would need its own gate;
- the subagent form in §2.3, which §2.3 names as the alternative "if gate 0 says explore needs more than half a window",
  which is what it says;
- whether C12's 75% summarizing, which this read places near the 80th percentile of first edits, should go ahead as
  drafted.

## Gate 0b: a trigger keyed on stuck behavior (fixed 2026-11-30 15:22 PST, commit a0d76a2, before any reading)

After the stop above, the owner chose to try a trigger keyed on stuck behavior (15:21), over the same 396 runs with
the same tool. The candidates, gates and pick rule came from the owner through the coordinator. The precise readings
below were written and committed before the tool was run with them.

**Candidates** (each is recorded, whatever it shows):

- **R3, R5:** the 3rd (5th) unchanged repeat of one call. Repeats are counted exactly as `loop.RepeatGuard` counts them:
  the call's key is `loop.CallKey`, its result is the result less notes (`loop.StripNotes`), and a different result
  starts its count again. R*k* fires when a result in request *i*'s results takes some call's count to *k*.
  `stop_repeats` stops the turn when a count reaches 8 (`loop.RepeatLimit`).
- **G4, G6:** the run has seen gold in the results of request *g*, the first such request, and then the results of
  *k* more requests (*g*+1 to *g*+*k*) apply no file change.

**When it fires.** The handoff replaces the explore budget and keeps the rest of proposal §2.1. It fires only in the
explore phase, while the turn has applied no edit, and at most once per turn.
- A trigger met in request *i*'s results fires before request *i*+1, provided no applied edit (the corrected rule
  above) is in the results of requests 1 to *i*.
- It counts as fired when the run sent request *i*+1. It also counts when request *i* was the run's last and its
  results include a tool call, so that the loop would have sent another request had a guard or the window not stopped
  it.

**Gates** (each must pass):

- (a) of passing runs, the share where the trigger never fired, meaning the first applied edit came first: at least 80%;
- (b) of failing runs where it fired, the share that had seen gold before it fired: at least 70%;
- (c) of failing runs, the share where it fired: at least 50%.

**Pick:** among candidates passing all three, the highest (c). A tie goes to the earlier-firing candidate, the one with
the lower mean fire request over the failing runs where it fired. If none passes, the handoff stops for good.

**Also reported, never used for the pick:** each candidate's fires on passing runs after their first edit, if the
explore-phase condition were dropped. This shows what that condition protects.

### Gate 0b's read (15:25 PST): R3 passes and is picked

`go run ./tools/replayhandoff -mirrors ~/tack-runs/e1/mirrors -trigger R3,R5,G4,G6 <the same 7 results files>`, with
output `replayhandoff-gate0b.txt` and per-run dump `runs-gate0b.jsonl` in the same directory. It scored all 396 runs
with none missing.

| trigger | (a) passing runs where it never fired (≥ 80%) | (b) failing runs where it fired, gold seen first (≥ 70%) | (c) failing runs where it fired (≥ 50%) | mean fire request, failing | passing runs it would hit after their first edit, if not explore-only | all three |
|---|---|---|---|---|---|---|
| R3 | 152/155 = 98.1% | 148/159 = 93.1% | 159/241 = 66.0% | 18.5 | 8 | **pass** |
| R5 | 153/155 = 98.7% | 141/152 = 92.8% | 152/241 = 63.1% | 20.7 | 8 | pass |
| G4 | 110/155 = 71.0% | 228/228 = 100% | 228/241 = 94.6% | 8.1 | 95 | fail (a) |
| G6 | 117/155 = 75.5% | 227/227 = 100% | 227/241 = 94.2% | 10.1 | 60 | fail (a) |

**The pick is R3,** the higher coverage of the two that pass. (b) is 100% for G4 and G6 by construction: they fire only
after gold has been seen.

**When R3 fires, the window is nearly full.** This was measured after the pick and is not part of the gate. Over the 162
runs where R3 fires (159 failing, 3 passing), the prompt of the request before the fire has a median of 14,485 tokens
(p25 14,230, p75 14,902, max 16,219), about 88% of 16,384. This has two consequences:

- **R3 fires at the cliff, not before it.** The C10 record shows the failures repeat once the window's results come back
  as "window nearly full" notes. R3 mostly detects that state, about where `compact_at_cliff` acts (C10, d = +1, not
  shown). The handoff differs in what it puts in place of the history: the model's own findings and a re-read of the
  named symbols, instead of a compacted transcript.
- **The findings request has little room.** At the median, about 1.9k tokens remain for the findings call. At p75 about
  1.5k remain, and at the maximum there are none. The build must bound the findings output and use the
  mechanical-anchor fallback when the request cannot fit.

Failing runs where R3 fires, by task: 1: 13, 2: 23, 3: 15, 4: 12, 5: 17, 6: 24, 7: 18, 8: 10, 9: 26, 10: 1.
