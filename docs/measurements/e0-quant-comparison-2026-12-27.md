# Multi-quant E0 comparison and content-addressed reuse check on nobara, 2026-12-27

<!-- citations-at: tack ef30823, goinfer 9fd565140 -->

Pre-registered under [`e0-preregistration-2026-10-16.md`](e0-preregistration-2026-10-16.md) before any run. Manifest: [`eval/e0/nobara-quant-2026-12-27.toml`](../../eval/e0/nobara-quant-2026-12-27.toml).

## Pre-registration (written and committed BEFORE any run)

**Why.** `tack` defaults to `goinfer`'s `int4` on 8 GB cards (`DESIGN §15.1`), while `goinfer` also serves `int8int8`, `q4k`, native low-bit GGUF blocks (`-native-dense`, e.g. `IQ4_XS`), and reconstructed ModelOpt `NVFP4`. Parity tests verify kernel equivalence to a reference forward pass; they do not measure what each precision costs or buys on `tack`'s frozen E0 agent instrument (admitted context on 8 GB VRAM, `goinfer-serve check`, 20-task `T=0` tool-use smoke `score ± SE`, cold/append/rewrite TTFT at 4k/8k/15k, and decode `tok/s`). In the same run we verify PR `#366`'s content-addressed `serve_key` / `cell_key` reuse (`-reuse-from` and `-resume`, `internal/eval/reuse.go:armKeys`) live on `nobara`.

**Arms (11 arms across 5 checkpoints on `nobara` NVMe `~/models`, `ctx = [16384, 8192]`, `cuda-resident`).**
1. **Qwen3-1.7B (3-way):** `qwen3-1.7b-int8int8-cuda` (`bf16 -> int8int8`), `qwen3-1.7b-int4-cuda` (`bf16 -> int4`), and `qwen3-1.7b-nvfp4-cuda` (ModelOpt `NVFP4` safetensors reconstructed into `int8int8` so weight error reflects `NVFP4` E2M1 without a second 4-bit re-quantization).
2. **Qwen3-4B (2-way):** `qwen3-4b-int8int8-cuda` (`bf16 -> int8int8`, testing 8-bit VRAM fit at 16k/8k on an 8 GB card) vs `qwen3-4b-int4-cuda` (`bf16 -> int4`).
3. **Qwen3-4B-Instruct-2507 `IQ4_XS` (2-way):** `qwen3-4b-2507-iq4xs-native-cuda` (`-native-dense`, native `IQ4_XS` blocks) vs `qwen3-4b-2507-iq4xs-int4-cuda` (`-quant int4` re-quantization).
4. **Qwen3-8B `Q4_K_M` (2-way):** `qwen3-8b-q4k-cuda` (`-direct-load -quant q4k`) vs `qwen3-8b-int4-cuda` (`.int4.cuda.v19.giw`).
5. **Gemma-4-E2B (2-way):** `gemma4-e2b-q40-cuda` (`Q4_0` GGUF `--direct-load`) vs `gemma4-e2b-int4-cuda` (`gemma-4-E2B-unq.int4.ple4.cuda.v19.giw`).

**Protocol, rules, and wall-time budget.**
- **Step 1 (`-fit-only` preflight, ~2 min):** Run `tack eval models -fit-only` across all 11 arms with the timing lock free; verify every arm resolves under `/home/francis/models` and writes zero `.giw` sidecars. Any arm that CUDA declines or refuses at `[16384, 8192]` is recorded per E0's rule (`fail` on refusal, `void` on unexpected CPU fallback).
- **Step 2 (Timed E0 run, ~25–35 min):** Run `tack eval models` under `nobara`'s exclusive `~/.goinfer-timing.lock` (`internal/eval/runner.go:Run`). Each arm is graded by E0's unchanged rule (`internal/eval/runner.go:gradeArm`: `eligible` at window `≥ 8192`, `check` ok, `smoke ≥ 17/20` on both runs, `0` malformed; `parked` at `14–16/20` and `≤ 1` failed check row; else `fail`). Alongside E0's `pass/20` counts we report binomial `p ± SE` ($\sqrt{p(1-p)/20}$) and paired task-level differences within each checkpoint's quant group.
- **Step 3 (Live content-identity reuse check, <10 s):**
  - Run `tack eval models -fit-only -reuse-from <run1>/results.jsonl` into a fresh output directory and verify every measured arm emits `"reused": true` on `serve_key` with **0** server spawns.
  - Re-run `tack eval models -resume` on `<run1>` and verify all completed `cell_key` arms skip in `< 1 s`.

## What ran

- **Box:** `nobara` (Ryzen 7 3700X 16 threads, 64 GB RAM, NVIDIA GeForce RTX 2070 SUPER 8 GB, driver `620.85.02`). Every checkpoint path resolved physically under `/home/francis/models` on local NVMe (`/dev/nvme0n1p3`); zero `.giw` sidecars were created (`df /home` unchanged before and after).
- **Builds:**
  - `goinfer-serve`: `9fd565140` (`~/tack-runs/bin/goinfer-serve-cuda-9fd565140`, sha256 `12f14bb7c0227bf8…`, static `linux/amd64` `-tags cuda`).
  - `tack`: `1a80eb1` (`~/tack-runs/bin/tack-1a80eb1`, clean build `vcs.modified=false`; pre-run `-fit-only` at `be7c005` caught that `/admin/models/load` clears CLI `quantSet` on a plain `Q4_K_M.gguf`, so `qwen3-8b-int4-cuda` was pointed directly at `Qwen3-8B-Q4_K_M.int4.cuda.v19.giw` in `1a80eb1` before any timed data ran).
- **Timeline and power-spike recovery:**
  - `-fit-only` preflight: `08:37:20–08:39:01 PST` (`1m40s`, 11/11 admitted `cuda-resident`) plus `08:44:35–08:44:45 PST` (`10s` delta check on `qwen3-8b-int4-cuda`).
  - Timed session 1 (`11:55:00–12:58:33 PST`): completed Pair 1 (`Qwen3-1.7B` × 3) and Pair 2 (`Qwen3-4B` × 2) in `7m03s`, then ran `56m30s` into `qwen3-4b-2507-iq4xs-native-cuda` (`ttft 32/36`) when a house power spike rebooted `nobara`.
  - Timed session 2 (`13:59:04–15:19:11 PST`): waited for post-boot load to settle (`loadavg_1m = 1.47 ≤ 1.5`), archived pre-spike lines to `results.pre-spike.jsonl` while keeping the 5 completed verdicts in `results.jsonl`, ran Pairs 4 & 5 (`13:59–14:09`), then ran full `-resume -reuse-from results.pre-spike.jsonl` (`14:09–15:13`, skipping the completed `cell_key` arms and running Pair 3 `qwen3-4b-2507-iq4xs-native-cuda` + `qwen3-4b-2507-iq4xs-int4-cuda` back-to-back so zero checkpoint pairs straddled the reboot), followed by `run2` (`-fit-only -reuse-from`) and `run3` (`-resume`).
- **Records on `nobara`:** `~/tack-runs/phase3-2026-12-27/` (`track-b-fit/`, `track-b-run1/results.jsonl`, `track-b-run1/results.pre-spike.jsonl`, `track-b-run1/check-*.txt`, `track-b-run2-fit-reuse/results.jsonl`, `track-b.log`, `track-b-resume.log`).

## Multi-quant E0 results

Note on `goinfer-serve check` at `9fd565140`: `serve check` now runs **14** checks (up from 10 in October 2026), adding a 4,419-token `tools, agent request` row built from `opencode v2.5.1`. Arms that passed `19/20` on smoke and failed *only* that 1 new `serve check` row (`failed_rows = 1`) grade **`parked`** under `internal/eval/runner.go:gradeArm` (`eligible` requires `checkOK && lo >= 17`). Only `qwen3-4b-2507-iq4xs-native-cuda` passed all 14 `serve check` rows (`0` failed rows).

| group | arm | decode path (weights) | admitted `-ctx` | `check` fails | smoke (`run1, run2 / 20`) | smoke `p ± SE` | malformed | decode `tok/s` (median) | VRAM peak | E0 verdict |
|---|---|---|---|---|---|---|---|---|---|---|
| **1. Qwen3-1.7B** | `qwen3-1.7b-int8int8-cuda` | `cuda-resident (int8int8)` (`1.90 GiB`, 2 KV slots) | 16,384 | 1 | `15, 14` | `0.70 ± 0.102` | 0 | `176.3` | `6,249 MiB` | **parked** |
| | `qwen3-1.7b-int4-cuda` | `cuda-resident (int4)` (`1.32 GiB`, 3 KV slots) | 16,384 | 2 | `13, 14` | `0.65 ± 0.107` | 0 | `248.0` | `7,451 MiB` | **fail** |
| | `qwen3-1.7b-nvfp4-cuda` | `cuda-resident (int8int8)` (`1.90 GiB`, 2 KV slots) | 16,384 | 2 | `16, 16` | `0.80 ± 0.089` | 0 | `175.9` | `6,249 MiB` | **fail** |
| **2. Qwen3-4B** | `qwen3-4b-int8int8-cuda` | `cuda-resident (int8int8)` (`3.75 GiB`) | 16,384 | 1 | **`19, 19`** | `0.95 ± 0.049` | 0 | `84.1` | `7,325 MiB` | **parked** |
| | `qwen3-4b-int4-cuda` | `cuda-resident (int4)` (`2.27 GiB`) | 16,384 | 1 | **`18, 18`** | `0.90 ± 0.067` | 0 | `126.0` | `5,805 MiB` | **parked** |
| **3. Qwen3-4B-2507 `IQ4_XS`** | `qwen3-4b-2507-iq4xs-native-cuda` | `cuda-resident (int4)` (`2.16 GiB`, `-native-dense`) | 16,384 | **0** | **`18, 18`** | `0.90 ± 0.067` | 0 | `54.5` | `5,406 MiB` | **eligible** |
| | `qwen3-4b-2507-iq4xs-int4-cuda` | `cuda-resident (int4)` (`2.27 GiB`, re-quantized) | 16,384 | 1 | `17, 17` | `0.85 ± 0.080` | 0 | `126.4` | `5,802 MiB` | **parked** |
| **4. Qwen3-8B `Q4_K_M`** | `qwen3-8b-q4k-cuda` | `cuda-resident (q4k)` (`5.20 GiB`) | 16,384 (8,192 w/ desktop) | 1 | **`19, 19`** | `0.95 ± 0.049` | 0 | `75.0` | `7,778 MiB` | **parked** |
| | `qwen3-8b-int4-cuda` | `cuda-resident (int4)` (`4.80 GiB`) | 8,192 (16,384 solo) | 1 | **`19, 19`** | `0.95 ± 0.049` | 0 | `76.0` | `6,794 MiB` | **parked** |
| **5. Gemma-4-E2B** | `gemma4-e2b-q40-cuda` | `cuda-resident (int4)` (`2.59 GiB`, 4 KV slots) | 16,384 | 1 | `16, 16` | `0.80 ± 0.089` | 0 | `135.8` | `3,264 MiB` | **void** (TTFT probe) |
| | `gemma4-e2b-int4-cuda` | `cuda-resident (int4)` (`2.59 GiB`, `.int4.ple4`, 4 KV slots) | 16,384 | 1 | `13, 13` | `0.65 ± 0.107` | 0 | `135.4` | `3,264 MiB` | **void** (TTFT probe) |

### Time to first token (ms, median of 3 repeats)

| arm | cold `4k / 8k / top` | append `4k / 8k / top` | rewrite `4k / 8k / top` | top size |
|---|---|---|---|---|
| `qwen3-1.7b-int8int8-cuda` | `791 / 1,832 / 3,795` | `233 / 303 / 426` | `240 / 319 / 437` | 15,360 |
| `qwen3-1.7b-int4-cuda` | `759 / 1,592 / 3,526` | `94 / 277 / 188` | `214 / 292 / 413` | 15,360 |
| `qwen3-1.7b-nvfp4-cuda` | `790 / 1,739 / 3,752` | `232 / 301 / 429` | `241 / 317 / 440` | 15,360 |
| `qwen3-4b-int8int8-cuda` | `1,584 / 4,040 / 8,942` | `487 / 315 / 867` | `234 / 636 / 480` | 15,360 |
| `qwen3-4b-int4-cuda` | `1,694 / 3,789 / 8,545` | `414 / 305 / 790` | `223 / 559 / 788` | 15,360 |
| `qwen3-4b-2507-iq4xs-native-cuda` | **`81,280 / 175,411 / 368,750`** | **`10,403 / 12,109 / 14,684`** | **`9,910 / 12,304 / 15,649`** | 15,360 |
| `qwen3-4b-2507-iq4xs-int4-cuda` | `1,496 / 3,554 / 8,238` | `219 / 304 / 443` | `224 / 308 / 465` | 15,360 |
| `qwen3-8b-q4k-cuda` | `3,398 / 7,275 / 15,365` | `750 / 888 / 1,066` | `703 / 842 / 1,196` | 15,360 |
| `qwen3-8b-int4-cuda` | `2,492 / 4,486 / —` | `616 / 713 / —` | `597 / 692 / —` | 7,168 |
| `gemma4-e2b-q40-cuda` | void (tool call buffered) | `451 / 674 / 742` | void | 15,360 |
| `gemma4-e2b-int4-cuda` | `~3,341 / 7,391 / 16,720` (partial) | `495 / 713 / 831` | void | 15,360 |

## What each precision pair shows

1. **Re-quantizing low-bit `IQ4_XS` vs `-native-dense` (`Qwen3-4B-Instruct-2507`): quality win vs `45×` prefill cliff.**
   - `-native-dense` (`2.16 GiB` weights) was the **only** arm in the entire matrix to pass all 14 `goinfer-serve check` rows (`0` failed rows, passing the 4.4k-token `tools, agent request` check) and scored `18/20` on smoke (**`eligible`**). Re-quantizing that already-4-bit `IQ4_XS` GGUF into `int4` (`2.27 GiB`) failed `tools, agent request` and lost smoke task 4 (`17/20`, **`parked`** — answered in prose without calling `read` on `go.mod`).
   - However, `-native-dense` lacks a tensor-core batched prefill GEMM on CUDA: cold TTFT jumped **`54×` at 4k (`81.3 s` vs `1.50 s`)** and **`44.8×` at 15.4k (`368.8 s` vs `8.24 s`)**, append TTFT jumped **`33×` (`14.7 s` vs `0.44 s`)**, and decode dropped `2.32×` (`54.5` vs `126.4 tok/s`). Until CUDA has a batched/dequant-GEMM prefill path for `-native-dense`, `-native-dense` is unusable for interactive multi-turn agent prefills despite its superior accuracy.
2. **`bf16 -> int8int8` vs `bf16 -> int4` (`Qwen3-4B` and `Qwen3-1.7B`): `+1` smoke task for `int8int8`, `1.4–1.5×` decode speed and `1.5 GiB` VRAM headroom for `int4`.**
   - On `Qwen3-4B`, both precisions fit `-ctx 16384` on 8 GB VRAM (`7,325 MiB` vs `5,805 MiB` peak); `int8int8` scored `19/20` (missing only task 1's `_test.go` glob) while `int4` scored `18/20` (also missing task 13's `.github` glob) and decoded `1.50×` faster (`126.0` vs `84.1 tok/s`).
   - On `Qwen3-1.7B`, `int4` decoded `1.41×` faster (`248.0` vs `176.3 tok/s`) and dropped from `15, 14 / 20` (`parked`, 1 check failure) to `13, 14 / 20` (`fail`, 2 check failures: failed to initiate tool calls on tasks 0, 4, 8, 18). ModelOpt `NVFP4` reconstructed into `int8int8` matched `bf16 -> int8int8` speed identically (`175.9 tok/s`, `3.75 s` cold 15.4k TTFT) and scored `16, 16 / 20` on smoke (still failing 2 `serve check` rows at 1.7B scale).
3. **`q4k` vs `int4` right at the 8 GB VRAM ceiling (`Qwen3-8B`).**
   - Quality was **identical** on smoke (`19, 19 / 20`, both missing only task 1) and `serve check` (`1` failed row).
   - `int4` (`4.80 GiB` weights) saved `0.40 GiB` of weights and `~984 MiB` peak VRAM over `q4k` (`5.20 GiB` weights, `7,778 MiB` peak) and prefilled `4k` cold **`1.36×` faster** (`2.49 s` vs `3.40 s`). Because `Qwen3-8B` sits within ~250 MiB of the 8 GB card's 16,384-context boundary, ~260 MiB of desktop/driver context shifts which arm admits `16,384` vs `8,192` (`q4k` was refused at `16,384` with the desktop compositor running and admitted `16,384` headless right after boot; `int4` admitted `16,384` solo in `-fit-only` and dropped to `8,192` immediately following `q4k`'s child teardown when `2.59 GiB` vs `2.65 GiB` needed was free).
4. **Gemma-4-E2B `Q4_0` vs `int4.ple4` (4-bit per-layer embeddings) and TTFT probe interaction.**
   - `Q4_0` (`--direct-load`) scored **`16, 16 / 20`** on smoke (`135.8 tok/s`), whereas `gemma-4-E2B-unq.int4.ple4.cuda.v19.giw` dropped **3 tasks** to **`13, 13 / 20`** (`135.4 tok/s`, reproducibly missing tasks 4, 5, and 15 across all 6 smoke passes).
   - Both Gemma-4 arms ended `void` on `internal/eval/runner.go:ttft` because `ttftRequest` sends `Tools: p0Tools` with `MaxTokens: 16`; under `goinfer`'s native `gemma4` tool grammar, Gemma 4 frequently opens a `<|tool_call>` on repository text, which `goinfer-serve` buffers past 16 tokens without streaming text or thinking deltas (`append` cells streamed prose normally in `451–831 ms`).

## Content-addressed reuse verification (PR `#366`)

1. **Cross-run `serve_key` `check` reuse during live resume:** In session 2 (`-resume -reuse-from results.pre-spike.jsonl`), `qwen3-4b-2507-iq4xs-native-cuda` (`serve_key b3633ce105bbf62cdaf67f9b`) and both re-tried Gemma-4 arms (`34df6acdbc9aff555c73f85e`, `dba99da99b5b9bf177be1b39`) reused their completed `goinfer-serve check` records in **`0 s`** (`"reused": true`), saving ~12–15 s per arm while still running all timed phases fresh.
2. **`-fit-only -reuse-from` (`run2`):** Running `tack eval models -fit-only -reuse-from track-b-run1/results.jsonl -out track-b-run2-fit-reuse` reused **11 of 11** arms by `serve_key` in **`0 s` (`done in 0s`, `rc = 0`)** with **0** `goinfer-serve` processes spawned (vs `1m40s` cold).
3. **`-resume` (`run3`):** Re-running `tack eval models -resume -out track-b-run1` skipped all **9 of 9** completed non-void arms (`eligible`, `parked`, `fail`) by `cell_key` in **`0 s`**, and — matching `internal/eval/reuse.go:reusableForRun` — refused to skip the **2 `void`** Gemma-4 arms so a `void` measurement is never silently cached as done.

## Addendum: Gemma-4-E2B re-read under Amendment 12 (2026-12-27)

Following Amendment 12 (`e0-preregistration-2026-10-16.md`: `internal/eval/runner.go:firstTokenOf` accepts a finished response carrying a `tool_use` block when no `text` or `thinking` delta streamed inside `ttftMaxTokens`, recording `first_kind: "tool_use"` from `resp.Usage.TTFTMS`), both Gemma-4-E2B arms were re-run on `nobara` (`22:01:17–22:06:51 PST`, `5m34s` total, idle load `0.03`, `tack b489c30`, `goinfer 9fd565140`, `-reuse-from track-b-run1/results.jsonl`, records in `~/tack-runs/phase3-2026-12-27/track-b-gemma4-ttft-fix/`).

- **Cross-revision `serve_key` reuse:** Because `serve_key` excludes `TackRev` (`internal/eval/reuse.go:armKeys`), both arms reused their deterministic `goinfer-serve check` results across the `tack` revision bump (`1a80eb1 -> b489c30`) in **`0 s`** while running fresh `cell_key` timed probes.
- **Zero `void` requests (`72 / 72` TTFT probes succeeded across both arms):** `first_kind` was `"tool_use"` on `19 / 27` recorded repeats for `gemma4-e2b-q40-cuda` and `12 / 27` for `gemma4-e2b-int4-cuda` (the remaining repeats streamed `"text"` when a longer tool call was cut off at 16 tokens or after `appended` supplied `tool_result`). In cells where `"tool_use"` and `"text"` repeats appeared side by side (`gemma4-e2b-int4-cuda` cold `4k`: `3,293 ms` `tool_use` vs `3,296 ms` `text`; cold `15,360`: `16,654 ms` `tool_use` vs `16,671 ms` `text`), `timings.ttft_ms` and client delta arrival agreed within **`0.1%`**.

| arm | smoke (`run1, run2 / 20`) | cold `4k / 8k / 15,360` (ms) | append `4k / 8k / 15,360` (ms) | rewrite `4k / 8k / 15,360` (ms) | decode `tok/s` (median) | VRAM peak | E0 verdict |
|---|---|---|---|---|---|---|---|
| `gemma4-e2b-q40-cuda` | `16, 16` (`0` malformed) | `3,271 / 7,301 / 16,550` | `445 / 671 / 742` | `397 / 632 / 864` | `136.4` | `3,266 MiB` | **parked** |
| `gemma4-e2b-int4-cuda` | `13, 13` (`0` malformed) | `3,296 / 7,364 / 16,654` | `484 / 710 / 831` | `406 / 634 / 869` | `135.9` | `3,266 MiB` | **fail** |
