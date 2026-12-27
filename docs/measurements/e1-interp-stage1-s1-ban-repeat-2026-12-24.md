# E1 Stage 1 Screen 1 (`ban_failed_repeat`): result (2026-12-24)

**Verdict: KILL / leave off (`B - A = -2/36`, failing the registered `>= +4/36` adoption bar).** Exact-object grammar
exclusion (`[run] ban_failed_repeat`) eliminated 100% of `repeat_loop` stops (`12 -> 0`) while keeping KV prefix reuse
warm (`103` vs `121` median prefilled tokens/request), but passes dropped from `17/36` (Arm A) to `15/36` (Arm B)
because exact-object bans trapped the model at the closing quote of `"path"` on `[window nearly full]` reads.

Registration: `docs/measurements/e1-interp-stage1-preregistration-2026-12-23.md` (Screen 1).

## What ran

- **Arms:**
  - **Arm A (`bundle-v1 + interp`):** `fit_window`, `stop_repeats`, `result_notes`, `instructions_head`,
    `refuse_duplicate_edits`, `verify_done`, `edit_tolerances`, `interp` (`profile = "none"`).
  - **Arm B (`+ ban_failed_repeat`):** Arm A plus `ban_failed_repeat`.
- **Order & sample:** Interleaved `A B B A A B` per task across E1's 12 tasks (`3` reps/arm = `36` runs/arm, `72` runs
  total, `0` void), `30m` per-run cap, `temperature=0.7`, `top_p=0.8`, `top_k=20`.
- **Builds & hardware:** Pinned `tack` `2c7a5fe` (`vcs.modified=false`) on macOS (AC power) driving pinned `goinfer`
  `45d87bc21` (`-tags=cuda`, `vcs.modified=false`) serving `Qwen3.6-35B-A3B` `q4_k_m` (`int4` `.giw` sidecar from fast
  local `~/models`) at `-ctx 16384`, `-moe-cache-experts`, thinking off, `cuda-resident (int4)` (`forced-call mode:
  grammar`) on an RTX 2070 SUPER (8 GB, driver `620.70.06`, Ryzen 9 5900XT, server load `0.78–1.32`).
- **Artifacts:** `~/tack-runs/e1/interp-stage1-2026-12-24/s1-ban-repeat/` (`runs/results.jsonl`, `calreport.md`).

## Results

| metric | Arm A (`bundle-v1 + interp`) | Arm B (`+ ban_failed_repeat`) | delta (`B - A`) |
|---|---|---|---|
| **Task passes** | **17 / 36** (8 tasks) | **15 / 36** (6 tasks) | **-2 / 36** |
| `done` stops | 11 | 13 | +2 |
| `repeat_loop` stops | 12 | **0** | **-12** |
| `window_full` stops | 13 | 16 | +3 |
| `budget` (`consecutive_errors=8/8`) stops | 0 | **5** | **+5** |
| `max_tokens` stops | 0 | 2 | +2 |
| Median wall time (max) | 65 s (214 s) | 84 s (619 s) | +19 s (+405 s) |
| Median prefilled tokens / request | 121 | 103 | -18 (KV warm) |
| Failing runs with `saw_gold_symbol` (`calreport -interp`) | 19 / 19 (100%) | 21 / 21 (100%) | — |
| `edit` runner-up hesitation turns (`>= 0.20` on failing runs) | 11 / 354 | 16 / 412 | +5 |

Per-task passes (`A` vs `B` out of 3): Task 1 `2-2`, Task 2 `1-0`, Task 3 `1-0`, Task 4 `2-1`, Task 5 `0-0`, Task 6
`0-0`, Task 7 `0-0`, Task 8 `2-3`, Task 9 `0-0`, Task 10 `3-3`, Task 11 `3-3`, Task 12 `3-3`.

## Root-cause diagnosis from transcripts

Inspecting all 5 `budget` failures (`task-01/B-3`, `task-02/B-2`, `task-02/B-3`, `task-05/B-1`, `task-07/B-3`) revealed
two interacting failure mechanisms:

1. **Closing-quote path-corruption trap:** Because `exclude_tool_calls` forbids only the exact `{name, input}` object,
   the model still picked `read` and emitted the full prefix `{"limit": 100, "offset": 200, "path": "…/banner_test.go`,
   hitting the grammar ban only at the final closing `"`. The only grammar-legal continuation was appending suffix junk
   (`banner_test.go.go`, `banner_test.go.go.go`, `banner_test.go_2`, `mcp/progress.go}}}`), tripping
   `consecutive_errors=8/8` (`budget`) — amplified by `banRepeatState` clearing failed calls after one step so the model
   oscillated between `banner_test.go_2` and `banner_test.go_2.go`.
2. **Banning `[window nearly full]` reads:** Every one of those 5 failures started after a `read` returned
   `[window nearly full: …]` (zero file lines shown because `bundle-v1` has no compaction). Banning that read could not
   free context room.

Notably, on thinking-off `Qwen3.6-35B-A3B` (unlike Gate 0's thinking-on replays), live `tool_vote` probabilities carried
real runner-up mass on stall turns (e.g. `read: 0.54, edit: 0.21`), and on Task 8 where context did not hit the cliff,
Arm B improved passes (`3/3` vs `2/3`, `0` `window_full` vs `2`).

## Decision and next step

`ban_failed_repeat` is left off (killed for profile adoption) and kept untouched so Screen 1 remains reproducible. Its
two root causes are addressed in the follow-up screen (`e1-interp-stage1b-preregistration-2026-12-24.md`) via
tool-name-level 1-step exclusion (`[run] ban_repeat_tool`, excluding at token 1 via `goinfer_interp.exclude_tools` while
ignoring `[window nearly full]` notes) and on-demand 4-layer `[run] salience_mask`.
