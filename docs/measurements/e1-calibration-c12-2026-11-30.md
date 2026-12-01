# E1 calibration C12: `summarize` and `summary_retrieve` on the 35B at 16k, the closing record (2026-11-30)

<!-- citations-at: 24b2074 -->

This is the closing record of the C12 screen, which finished on 2026-11-24 and had no record after its partial read
(`e1-summarize-screen-partial-2026-11-21.md`, tasks 1 to 4). It reads all 108 runs under the rule registered in
`e1-calibration-preregistration-2026-10-18.md` §18.1 (drafted 2026-11-09, registered at its size in
`e1-summarize-screen-registration-2026-11-16.md`). It adds no interpretation of its own: the numbers, the verdict the rule
gives, and the mechanism metrics as reported.

**Verdict, as registered.**
- **`summarize`: not shown.** B − A = +1 (B 17 of 36, A 16 of 36), inside the −1 to +1 band. Ties go to the do-nothing
  arm. `summarize` stays off.
- **`summary_retrieve`: not decided.** §18.1: it "is not decided if `summarize` is not shown: C − B is then reported, not
  acted on". C − B = +2 (C 19 of 36, B 17 of 36), which sits in the +2 to +3 band on its own, and is reported here and not
  acted on. `summary_retrieve` stays off.
- "Not shown" at 36 runs means not shown, not disproved (the registration's own words).

## What ran

- **Runs:** 108, 36 per arm, the 12 tasks of `eval/e1/calibration.jsonl`, 9 runs each in the registered order A B C C B A A
  B C. **0 void, 0 oracle errors.** All 108 on AC power. The launcher's first-block check passed, and every row's settings
  match the registration (calreport's "Builds and arms" table).
- **Arms as run:** A is the bundle (`fit_window`, `stop_repeats`, `result_notes`, `instructions_head`,
  `refuse_duplicate_edits`, `verify_done`, `edit_tolerances`); B adds `summarize`; C adds `summary_retrieve`. Masking off,
  snapshots on (ADR-006).
- **Model and server:** Qwen3.6-35B-A3B `q4_k_m` on nobara at `-ctx 16384`, `-moe-cache-experts`, thinking off, sampling
  0.7 / 0.8 / 20, a 30-minute cap, tack `36d1027` on every row.
- **One deviation from the registration:** goinfer-serve v0.24.1, not `00584c35`, because `00584c35` predates the `-fast`
  alias that is the summarizer, so B and C would have tested the fallback summarizer (recorded in the partial and in the
  launcher).
- **When:** in six blocks, every block's runs counted. Each task has its 9 runs.

  | tasks | night | finished |
  |---|---|---|
  | 1 | 2026-11-10, first run 22:58 | 2026-11-11 00:55 |
  | 2 to 4 | 2026-11-17 22:08 | 2026-11-18 03:20 |
  | 5 and 6 | 2026-11-22 20:46 | 2026-11-23 02:07 |
  | 7 and 8 | 2026-11-23 02:11 | 2026-11-23 06:39 |
  | 9 and 10 | 2026-11-23 22:05 | 2026-11-24 01:34 |
  | 11 and 12 | 2026-11-24 01:38 | 2026-11-24 02:11 |

  The launcher stopped once after task 1, on a settings check that treated `read = ["~/models"]` as a regular expression
  (the partial record has the fix).
- **C's mechanism check (§18.2)** passed on the first C run that summarized (task 2, C-1): its compaction carries the
  retrieved section ("Current code for the open threads"), 5,237 and 5,997 bytes in its two summaries.
- **The read:** `go run ./tools/calreport -rule sd=2.0,n=36 …/s12/runs/results.jsonl` for B − A. For C − B the same
  command was run on a copy of the rows with B's label as A and C's as B. Its output reads: d = +2, "parked", which §18.1
  makes a report and not an act, as above.
- **Raw data:** the Mac, `~/tack-runs/e1/c12-2026-11-10/s12/`: `runs/results.jsonl` (108 rows), each run's events and
  logs under `runs/task-NN/`, the cell checks, `cmech.txt`. The first 36 rows are also in
  `e1-summarize-screen-2026-11-10/results-tasks-1-4.jsonl`.

## Passes (the metric)

| task | A | B | C |
|---|---|---|---|
| 1 | 1/3 | 3/3 | 0/3 |
| 2 | 0/3 | 1/3 | 2/3 |
| 3 | 1/3 | 2/3 | 2/3 |
| 4 | 1/3 | 0/3 | 3/3 |
| 5 | 0/3 | 0/3 | 0/3 |
| 6 | 0/3 | 0/3 | 0/3 |
| 7 | 0/3 | 0/3 | 0/3 |
| 8 | 3/3 | 1/3 | 1/3 |
| 9 | 1/3 | 2/3 | 2/3 |
| 10 | 3/3 | 2/3 | 3/3 |
| 11 | 3/3 | 3/3 | 3/3 |
| 12 | 3/3 | 3/3 | 3/3 |
| **all** | **16/36** | **17/36** | **19/36** |

- **B − A = +1** and **C − B = +2**, against edges of 2 (1 sd) and 4 (2 sd) at the registered sd of 2.0.
- All three arms are at §2's bar (at least 4 passes on at least 2 tasks): 8 tasks each.

## Predictions, registered before any run (§18.2)

| prediction | observed |
|---|---|
| summaries fire in at least half of B's runs that pass 75% of the window | 29 of 29 such B runs had at least one summary |
| B's window-full stops are half of A's or fewer | A 11 (2 `window_full` and 9 prompt-too-long refusals), B 0 |
| the fallback rate is under 20% once the tier-1 check passes | 1 of 155 B summaries and 0 of 141 C summaries had no summarizer body |
| B − A between −2 and +3 | +1 |
| C − B between −2 and +2 | +2 |

## Mechanism metrics (reported, never used for adoption)

Stops, requests and wall time are calreport's. The summary figures are from each run's `events.jsonl`; where the
registration does not define a count, the definition used is stated.

- **Stops by reason:**

  | arm | cancelled (the 30-minute cap) | done | max_tokens | prompt-too-long | repeat_loop | window_full |
  |---|---|---|---|---|---|---|
  | A | 0 | 12 | 0 | 9 | 13 | 2 |
  | B | 10 | 18 | 5 | 0 | 3 | 0 |
  | C | 8 | 19 | 5 | 0 | 4 | 0 |

  Cap hits: A 0, B 10, C 8.
- **Requests and wall time per run:**

  | arm | requests: mean, median, range | wall s: total, median, max | first token ms: median, p90 |
  |---|---|---|---|
  | A | 19.1, 18, 6–36 | 6,382, 191, 347 | 2,454, 20,451 |
  | B | 41.4, 36, 7–101 | 35,637, 986, 1,800 | 6,790, 40,678 |
  | C | 34.3, 33, 7–81 | 32,351, 739, 1,800 | 6,908, 47,192 |

  Passing runs finished within 10 minutes: A 16 of 16, B 7 of 17, C 12 of 19.
- **Summaries per run (compactions with trigger `summary`):** B 155 in 29 of 36 runs (4.31 per run), C 141 in 27 of 36
  runs (3.92 per run). The first summary came at request 10 in B (median) and request 11 in C. A has none.
- **The summarizer's own requests (request 0),** counted apart: B 167 requests and C 153. Tokens, as prefilled plus
  output: the loop's requests A 486,274, B 2,409,685, C 2,352,731; the summarizer's B 825,566, C 694,190.
- **Fallback rate** (a summary without the summarizer's body): B 1 of 155, C 0 of 141.
- **Fault rate after a summary.** Definition used here: a `read`, `grep` or `glob` call after a summary whose tool and
  arguments are identical to one the summary removed. B 41 of 2,997 such calls after a summary (1.4%); C 101 of 2,475
  (4.1%).
- **In C, the retrieved sections:** 140 of C's 141 summaries carry the section; 722,083 bytes in all (about 5,158 per
  section) and 611 spans (about 4.4 per section). Definition used for "spans then read": the model later `read`s the same
  path as a span's path. 113 of the 477 (summary, path) pairs were read afterward (24%).
- **Guard firings** (calreport's §13.4 table): `fit_window` fired in 25 of A's runs (305
  firings), 22 of B's (148) and 24 of C's (191).

## What this record does not do

- It does not choose between the two mechanisms or explain the pass counts; the metrics above are as reported.
- It does not change DESIGN or any default: `summarize` and `summary_retrieve` were off by default and remain so.
- It does not re-read the tier-1 summary check (`tools/summarycheck`) that §18.2 runs before the screen.
