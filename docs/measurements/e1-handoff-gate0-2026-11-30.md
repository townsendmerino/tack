# E1 handoff gate 0: the explore budget against the 35B's 16k runs (2026-11-30)

<!-- citations-at: 24b2074 -->

**Verdict: the gate missed twice, and the candidate stops before any build.** At the proposed 50% budget, 61.3% of
passing runs had applied their first edit before the handoff would fire; the gate is 80%. At the one allowed move, 60%,
the share is 75.5%. The failing-run side passed at both budgets (82.6% and 83.4% against 70%).

The gate is from `docs/design/proposal-design-review-2026-11-09.md` §2.4, as the owner adopted it on 2026-11-30: no
model, a replay over the existing runs, one move of the budget (to 40% or 60%) on a miss, and a second miss stops the
candidate. This is a no-model replay, so it has no pre-registration amendment of its own; the gate, its thresholds and
its stopping rule were fixed in §2.4 before this read.

## What was read

- **Runs:** every non-void run of Qwen3.6-35B-A3B `q4_k_m` at a served window of 16,384 in the C8 to C10 records. That
  is 396 runs (155 pass, 241 fail) under `~/tack-runs/e1/`: `c8-qwen36-2026-10-30/runs` and `runs16b`,
  `c9-screens-2026-10-31/s152` and `s153`, `c10-lean-2026-11-01/s161` and `s161b`, and `c10-cliff-2026-11-02/s162`. All
  arms are included: each is the bundle, with or without one screened lever. Every serve log shows `-ctx 16384`.
- **The tool:** `go run ./tools/replayhandoff -mirrors ~/tack-runs/e1/mirrors -budget B <results.jsonl...>`. The
  output and per-run dumps are in `~/tack-runs/e1/handoff-gate0-2026-11-30/` (`replayhandoff-0.5.txt`,
  `replayhandoff-0.6.txt`, `runs-0.5.jsonl`, `runs-0.6.jsonl`). It scored all 396 runs with none missing.
- **Definitions** (`tools/replayhandoff/main.go`):
  - **Fires:** before request *i* is sent, when that request's prompt (the server's `usage.prompt`) is at the budget
    and no earlier request's results applied an edit. No fire came from a request with no reported prompt.
  - **Applied edit:** an `edit` or `write` call that finished ok, which is also what the handoff counts. None of the
    passing runs that the handoff would interrupt edited through the shell (`sed -i`, redirection, `tee`, `patch`).
  - **Gold seen:** any line of `pilot.FixGold`'s symbol-widened gold in a tool result, as `replaycontext` scores it,
    counted before the fire or by the run's end when the handoff never fires.

## The read

| budget | tokens | passing runs edited before the budget (gate ≥ 80%) | failing runs that saw gold by then (gate ≥ 70%) |
|---|---|---|---|
| 50% | 8,192 | 95 of 155 = **61.3%** (miss) | 199 of 241 = 82.6% |
| 60% | 9,830 | 117 of 155 = **75.5%** (miss) | 201 of 241 = 83.4% |

40% was not read. Lowering the budget can only fire earlier, so it cannot raise the passing-run share.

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
- **The other half holds.** At either budget, about 83% of failing runs had seen gold before the handoff would fire
  (task 7 is the exception: 1 of 33). So the findings could name the code. The problem is when the handoff fires,
  not what it would say.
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
