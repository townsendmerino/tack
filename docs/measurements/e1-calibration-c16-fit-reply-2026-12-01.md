# E1 calibration C16 §22: fit_window's reply allowance at 1,024, on the 35B at 16k (2026-12-01)

<!-- citations-at: efc2eba -->

**Verdict: not shown.** A passed 13 of 36 and B 14 of 36, so d = B − A = +1. Against §22.1's table (sd 2.0, edges +2
and +4) that is "not shown: stays at the default". `fit_reply_tokens` stays 0, meaning `max_tokens`, as it ships. The
safety stop rule did not trigger: neither arm had a request refused as too long.

The registration is §22 of `e1-calibration-preregistration-2026-10-18.md` (Amendment C16), committed in efc2eba at
19:01 on 2026-11-30, before any run. This record reads the screen by that rule only.

## What ran

- **Arms:**
  - **A:** `fit_window`, `stop_repeats`, `result_notes`, `instructions_head`, `refuse_duplicate_edits`, `verify_done`,
    `edit_tolerances`. That is bundle-v1's seven, written out.
  - **B:** A plus `fit_reply_tokens = 1024` (arm setting `fit_reply_1024`).
  - The first-block check passed: B's configs had the setting, A's did not, and no other lever was on.
- **Build and server:** tack efc2eba, built clean from a pinned clone on both machines. goinfer v0.24.1 on nobara,
  Qwen3.6-35B-A3B `q4_k_m` at `-ctx 16384`, `-moe-cache-experts`, thinking off, `cuda-resident (int4)`. Sampling
  0.7 / 0.8 / 20, `max_tokens` 2,048, the 30-minute cap, snapshots on.
- **Run:** a job in the Mac's `night.py` (`c16-fit-reply-1024`), after MX7 (a)'s job. Its first task started at 23:14 PST
  on 2026-11-30, and its last result was written at 03:10 on 2026-12-01. The 12 calibration tasks ran A B B A A B, each
  run after the cell check: 72 runs, 72 counted, 0 void.
- **Cells:** nobara's load at the cells' starts was 0.47–3.84, with 42.1–42.3 GB available; the Mac's 1-minute load was
  1.09–7.29 (recorded only); on AC throughout.
- **Files:** `~/tack-runs/e1/c16-2026-11-30/`: `launch.sh`, `s22/runs/` (the runs), `calreport-c16.md` (the read) and
  `safety-c16.txt` (the safety counts). The launcher's log, with the first-block check and the safety count after each
  block, is `~/goinfer-logs/night/runs/2026-11-30/c16-fit-reply-1024.log`.

## The read (§22.1)

`go run ./tools/calreport -rule sd=2.0,n=36 s22/runs/results.jsonl`:

| task | A passes | B passes |
|---|---|---|
| 1 | 1/3 | 1/3 |
| 2 | 0/3 | 0/3 |
| 3 | 0/3 | 0/3 |
| 4 | 2/3 | 2/3 |
| 5 | 0/3 | 0/3 |
| 6 | 0/3 | 0/3 |
| 7 | 0/3 | 0/3 |
| 8 | 2/3 | 2/3 |
| 9 | 0/3 | 1/3 |
| 10 | 3/3 | 2/3 |
| 11 | 3/3 | 3/3 |
| 12 | 2/3 | 3/3 |
| **all** | **13/36** | **14/36** |

d = +1, against edges of 2 (1 sd) and 4 (2 sd): **not shown**. The allowance stays at the default. Passes moved on three
tasks (9, 10 and 12), by one each, in both directions.

## Safety (§22.1, its own stop rule)

| arm | (a) requests refused as too long | (b) `window_full` stops | (c) replies stopped at `max_tokens` |
|---|---|---|---|
| A | 0 | 12 | 2 |
| B | 0 | 16 | 5 |

- **The stop rule did not trigger.** It stops the screen when B's (a) exceeds A's by 8 or more; B − A was 0 at every
  block.
- **B had 4 more `window_full` stops and 3 more replies stopped at `max_tokens`.** Those were reported, not ruled on. A
  `window_full` stop is tack's own pre-send check ending the turn because the next request would not fit. B reaches it
  more often, which is what a smaller reserve does: it lets the results fill more of the window first. A reply stopped
  at `max_tokens` is the reply cut where the window had too little room for it.

## Mechanism metrics (reported, never used for adoption)

| arm | nearly-full notes | per run | runs with a note | first-note prompt, median | requests per run, mean | computed tokens |
|---|---|---|---|---|---|---|
| A | 273 | 7.58 | 26 | 13,907 | 20.2 | 522,846 |
| B | 210 | 5.83 | 26 | 14,884 | 17.2 | 511,742 |

- **Notes:** counted as the tool results that begin with `fit_window`'s "[window nearly full" note.
- **First-note prompt:** the prompt of the request whose results first held such a note. It is not paired: the two
  arms' runs are different runs, unlike the replay's.
- **Computed tokens:** the prefilled and output tokens of every request, from the runs' events.

## Against the predictions (§22.2, from the replay's first reading)

| prediction | result | |
|---|---|---|
| B's first note later by 300 to 1,000 tokens at the median | +977 (13,907 to 14,884) | met |
| B has 25% to 55% fewer nearly-full notes | 23% fewer (273 to 210) | missed, narrowly |
| B's prompt-too-long refusals exceed A's by 0 to 3 | 0 | met |
| passes, B − A between −1 and +3 | +1 | met |

The predictions were written from `e1-window-estimate-2026-11-30.md`'s first reading. Its corrected figures, landed in
#244 after §22 was committed, change two things for this read:
- **The shift.** The replay's first-note shift at 1,024, paired run by run, is a median of +671 tokens (p10 +299, p90
  +1,151). The 650 the registration quoted was two medians over different runs. The screen's unpaired +977 is inside
  the replay's p10 to p90.
- **The overruns.** The replay bounds the one-step overrun rate at 1,024 between 0.11% and 11.3% of limited responses,
  and cannot place it closer. The registration quoted "about 0.3 points". The screen's own counts are the measure the
  replay could not give: no request refused as too long in either arm, with 4 more `window_full` stops and 3 more
  `max_tokens` replies in B.

## What it means

- **The reply allowance at 1,024 does what the replay said to the mechanism.** The first note comes about a thousand
  tokens later and a fifth fewer notes are given, with no refusal from the server.
- **It does not show a change in passes.** +1 on 36 a side is inside one sd.
- **Proposal §3 applies, as §22.2 said it would.** Passes moved on three tasks only. Tasks 10, 11 and 12 pass in nearly
  every run, and 2, 3, 5, 6 and 7 in none, so the screen carried little information for a gain of a pass or two. A
  not-shown result here does not show the allowance does nothing on a set with more room.
- **Nothing is adopted, and nothing more is run for this setting** without the owner's decision.
