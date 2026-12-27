# E1 Stage 1b follow-up screens (`salience_mask` on-demand + `ban_repeat_tool`): registration (2026-12-24)

**Status: pre-registered before any live run.** Follow-up to Screen 1 (`e1-interp-stage1-s1-ban-repeat-2026-12-24.md`,
where exact-object `ban_failed_repeat` scored `15/36` vs `17/36` due to closing-quote path corruption on
`[window nearly full]` reads) and an early-stopped Screen 2 check on Task 1 `B-1` (which showed `salience_mask` worked
functionally — stubbing 1 low-density block vs 2 in Arm A and passing — but requesting 10-layer `block_salience` on all
16 turns added ~720 s/run, risking 30-minute cap confounding).

## Changes under test

1. **Fast on-demand `[run] salience_mask` (`goinfer` default `4` sampled full-attention layers, `tack` `wantSalience`):**
   Requests `block_salience` only once `lastPrompt >= 50%` of the served window AND an unmasked age-eligible observation
   still lacks a salience score, cutting salience passes from ~16/turn (10 layers) to ~1–2/turn (4 layers, matching
   Gate 0's `+34.4%` false-eviction reduction).
2. **Tool-name-level stall breaker (`[run] ban_repeat_tool` + `goinfer_interp.exclude_tools`):**
   Excludes a repeated read-only tool (or a non-edit tool that failed twice in a row) **at the tool-name token** for one
   request while keeping the system prompt and KV prefix cache byte-identical, and explicitly ignores
   `[window nearly full: …]` cliff notes.

## Arms and execution

Both screens run interleaved `A B B A A B` across E1's 12 tasks (`3` reps/arm = `36` runs/arm, `72` runs/screen), `30m`
cap, `Qwen3.6-35B-A3B` `q4_k_m` (`int4` `.giw` from fast local `~/models`, `-ctx 16384`, `-moe-cache-experts`, thinking
off, `cuda-resident`, `forced-call mode: grammar`) on an RTX 2070 SUPER (8 GB, driver `620.70.06`), under the exclusive
timing lock with heavy-load cells voided and re-run in place.

| screen | arm A (control) | arm B (treatment) | question |
|---|---|---|---|
| **2 (fast `salience_mask`)** | `bundle-v1` + `mask_observations` + `compact_at_cliff` + `interp` | Arm A + `salience_mask` | Does density-ranked compaction beat deterministic age/cliff compaction without cap hits? |
| **3 (`ban_repeat_tool`)** | `bundle-v1` + `interp` | Arm A + `ban_repeat_tool` | Does token-1 tool-name exclusion (skipping `[window nearly full]`) turn `repeat_loop` stalls into passes without path-corruption `budget` stops? |

## Decision rules

Same pre-registered bar as `e1-interp-stage1-preregistration-2026-12-23.md`:

- **Adopt:** `B - A >= +4` passes of `36` (`>= +2 SD`), with zero net increase in `window_full` or `cap` stops.
- **Ambiguous → parked (`+1` to `+3` of `36`):** Keep setting off by default; optional second order-reversed pass only
  if the primary mechanism metric improves `>= 30%` (Screen 2: post-compaction re-reads; Screen 3: `repeat_loop` stops
  with `0` path-corruption `budget` stops).
- **Kill / leave off (`<= 0` of `36`):** Do not adopt; commit the negative record.
