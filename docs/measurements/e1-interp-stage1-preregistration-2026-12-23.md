# E1 Stage 1 interpretability levers (`ban_failed_repeat`, `salience_mask`): registration (2026-12-23)

**Status: pre-registered before any live E1 run.** `Gate 0` offline CUDA replay (`199` post-retrieval turns across `828`
logged `16k` runs on an RTX 2070 SUPER, 8 GB, driver `620.70.06`, `Qwen3-8B` and `Qwen3.6-35B-A3B` `int4` `.giw`,
`--ctx 16384`) killed `[run] grounded_done` (`4/241 = 1.7%` incidence and `< 65%` Leave-One-Task-Out accuracy on
`Qwen3.6-35B-A3B`) and parked Stage 2 GPU probes and steering (`0/40 = 0.0%` `edit` runner-up hesitation `>= 0.20` at
`T=0.7`; held-out-task residual probes failed to clear `+0.75` AUROC over zero-kernel `tool_vote`). Two zero-new-weight
mechanisms survived `Gate 0` and are registered here for live interleaved ABBA screening on E1 calibration tasks.

## Questions

1. **Screen 1 (`ban_failed_repeat`, stall track):** On `Qwen3.6-35B-A3B` at `16k` (`87.6%` of logged E1 failures stall
   after already retrieving the gold symbol), does grammar-level exclusion of failed/refused calls on the immediate
   retry and unchanged repeated read-only calls until a file edit (`[run] ban_failed_repeat`, preserving 100% of the
   cached KV prefix) increase E1 task passes over `bundle-v1`?
2. **Screen 2 (`salience_mask`, context-eviction track):** Against deterministic age/version compaction
   (`bundle-v1 + mask_observations + compact_at_cliff`), does ranking non-superseded compaction candidates by per-token
   full-attention salience density (`salience / tokens`, stubbing the lowest-density 50% of candidate bytes first via
   `[run] salience_mask`) increase E1 task passes without increasing `window_full` stops?

## Arms and execution

Both screens run against one pinned `goinfer-serve` build (`Qwen3.6-35B-A3B` `int4` `.giw` from fast local `~/models`,
`-ctx 16384`, `-moe-cache-experts`, thinking as calibrated, `cuda-resident`) under the exclusive timing lock
(`~/.goinfer-timing.lock`). Because 36 paired `Qwen3.6-35B-A3B` E1 runs per arm exceed 2 hours, each screen is queued
to the night runner (`CLAUDE.md`, "Run budget"), recording server 1-minute load average and `MemAvailable` at every cell
start (heavy-load cells are void and re-run in interleaved order, never averaged).

| screen | arm A (control / do-nothing baseline) | arm B (treatment) | order |
|---|---|---|---|
| **1 — Stall grammar exclusion** | `bundle-v1` (`profile = "none"` + `bundle-v1`'s 7 settings + `interp`) | Arm A + `ban_failed_repeat` | `A B B A` per task across E1's 12 tasks (`3` reps/arm = `36` runs/arm) |
| **2 — Salience-density masking** | `bundle-v1` + `mask_observations` + `compact_at_cliff` + `interp` | Arm A + `salience_mask` | `A B B A` per task across E1's 12 tasks (`3` reps/arm = `36` runs/arm) |

## Metrics and decision rules

Primary metric: **paired task-pass difference `B - A`** (tests pass on the final workspace diff), analyzed paired by
`(task, rep)` and partitioned post-hoc by `tools/calreport -interp` (`saw_gold_symbol` vs. `never_saw_gold`).
Secondary mechanism metrics: `repeat_loop` + `cycle_loop` stops (Screen 1); `window_full` stops and post-compaction
re-reads of stubbed files (Screen 2); KV prefix reuse share (`kv.reused / prompt_tokens`).

- **Adopt into the next candidate bundle:** `B - A >= +4` passes of `36` (`>= +2 SD` over E1's binomial/task-paired noise
  floor, matching C12's adoption bar), with zero net increase in `window_full` stops.
- **Ambiguous → parked (`+1` to `+3` passes of `36`):** Keep the `[run]` setting available off by default; run a second
  order-reversed 36-run night pass only if the mechanism metric moved in the predicted direction by `>= 30%`
  (`repeat_loop` drop in Screen 1; post-compaction re-read drop in Screen 2); otherwise park.
- **Kill / leave off (`<= 0` passes of `36`):** Do not adopt; commit the negative record in `docs/measurements/`.
