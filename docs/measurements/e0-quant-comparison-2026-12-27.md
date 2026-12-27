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

## Results

*(Pending live run on `nobara` — populated after execution.)*
