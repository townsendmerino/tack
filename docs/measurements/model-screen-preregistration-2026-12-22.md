# Model screen for Inkling 2 Mini and Muse Glimmer 1.5: registration (2026-12-22)

<!-- citations-at: tack f511993, goinfer 26af7e738 -->

**Status: Step 0 fit-check and Arm B E0 check run 2026-12-22 on an RTX 2070 SUPER (8 GB); Arm B dropped at Step 0 E0,
Arm C confirmed CPU-fallback on 8 GB (needs ≥ 24 GB GPU / 32 GB Apple Silicon tier for a timed run).** Checkpoints for
Inkling 2 Mini (`Inkling-2-Mini-UD-Q2_K_XL.gguf`, 8.6 GB) and Muse Glimmer 1.5 (`Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf`,
15 GB) were downloaded to local `~/models`. This screen settles whether either model replaces `Qwen3.6-35B-A3B` as
`tack`'s default on its target hardware tier, so it is registered before any run (`CLAUDE.md`, "Rigor matched to stakes").

## Question

Does **Inkling 2 Mini** (8 GB CUDA / 16 GB Apple Silicon tier) or **Muse Glimmer 1.5** (24 GB GPU / 32 GB Apple Silicon
tier) clear `tack`'s E0 tool-calling bar and outperform the standing `Qwen3.6-35B-A3B` baseline on `suite-v1` (and, as a
follow-on, E1 edit tasks)?

## Arms

All checkpoints are read from fast local `~/models` (never an archive or network mount), served by one pinned
`goinfer-serve` build (`>= v0.27.0` plus `muse_glimmer` 1.5 template support; `allow_devel = true` in `config.toml`
until `internal/models/supervisor.go:GoinferVersion` moves past `v0.24.1`), and driven by one pinned `tack` build
(`interactive-v1`, window 32,768 where admitted, floor 16,384).

| arm | model | target tier | flags & wire notes |
|---|---|---|---|
| A, incumbent (do-nothing) | `Qwen3.6-35B-A3B` (`q4_k_m`) | 8 GB CUDA (and same-box baseline on ≥ 24 GB) | `-moe-cache-experts`, thinking off; E0 20/20, prefill ~110–150 tok/s, decode ~51 tok/s, 7/10 answered (216/216 grounded) on RTX 2070 SUPER 8 GB (`model-screen-2026-12-08.md`) |
| B | **Inkling 2 Mini** (`inkling2_loop`, 26B-A3.4B MoE, `Q4_K_M` or native MXFP4 GGUF) | 8 GB CUDA (+ host RAM) / 16 GB Apple Silicon | `-moe-cache-experts`; `thinking: disabled` sets `Thinking effort level: 0`; `forced_tool_call: "post-check"` |
| C | **Muse Glimmer 1.5** (`muse_glimmer`, dense 30B, QAT INT4 or NVFP4, ~15–16 GB weights) | 24 GB GPU / 32 GB Apple Silicon | dense (no expert cache); `forced_tool_call: "post-check"`; no thinking-off mode — run with `--reasoning-budget` on `goinfer-serve` (or API `reasoning_effort: "low"`; `-reasoning-effort` is a `goinfer-chat` CLI flag, not a `goinfer-serve` flag) and `probe_thinking = true` in E0 (`internal/eval/manifest.go:Arm.ProbeThinking`) |

**Muse Glimmer 1.5 wire constraints (from code audit):** `goinfer`'s `muse_glimmer` template has no thinking-off mode
(`low`/`medium`/`high`/`xhigh` only) and always reasons in `to=self`, matching Harmony (`e0-preregistration-2026-10-16.md`,
Amendment 9). Without `probe_thinking = true`, `goinfer-serve` drops `to=self` tokens under `tack`'s default
`"thinking":{"type":"disabled"}` and E0's `ttft`/`decode` probes void; without a low reasoning budget (via
`--reasoning-budget` on `goinfer-serve` or API `reasoning_effort: "low"`), default `xhigh` (strength 512) can exhaust E0
smoke's frozen `max_tokens = 256` before emitting a tool call. Keep each session within one calendar day because the
template dates its system prompt (`Current date: YYYY-MM-DD.`).

## Step 0: fit-check and E0 admission (cheap, before anything timed)

1. **Fit gate (actual banners, not arithmetic):** Run `tack eval models -fit-only` (recording `goinfer-serve`'s `fit:`
   and `decode path:` banners, or `goinfer-chat fit` prior to serving) at `-ctx 32768`, then `16384` if declined.
   - **8 GB CUDA (RTX 2070 SUPER) + host RAM:** Arm B (`-backend cuda -moe-cache-experts`) must come up `cuda-resident`
     at ≥ 16,384 (target 32,768). Arm C is dense (~15–16 GB) and is not expected to fit 8 GB VRAM; on 8 GB it is a
     `expect_fallback = "cpu"` fit probe only, never a timed GPU arm.
   - **16 GB Apple Silicon (M1 Pro, Metal):** Arm B must come up `metal-resident` at ≥ 16,384 at normal memory pressure
     (`kern.memorystatus_vm_pressure_level`). Arm C is expected not to fit 16 GB resident.
   - **24 GB GPU / 32 GB Apple Silicon:** Arms A, B, and C must each come up GPU-resident (`cuda-resident` or
     `metal-resident`) at ≥ 16,384 (target 32,768) on the same machine before any head-to-head comparison.
   - Any arm that falls back off its named GPU decode path or fails to admit ≥ 16,384 drops here.
2. **E0 smoke gate:** Run `tack eval models` (`goinfer-serve check` + frozen 2×20 `internal/eval/smoke.go:SmokeTasks` +
   E0 `ttft`/decode/footprint). Per `e0-preregistration-2026-10-16.md`: **≥ 17/20 on both runs with 0 malformed** and
   `check` exit 0 is **eligible**; **14–16/20** (0 malformed) is **parked**; **< 14/20** or any malformed call **fails**
   and drops before `suite-v1`.

## Measure (`suite-v1`)

`tools/drivesessions` on `tools/drivesessions/suite-v1.txt` (4 conversations, 20 paired prompts), plan mode,
`interactive-v1`, `-turn 20m`, one pass per surviving arm, graded blind by `tools/gradeanswers` (same rules as
`model-screen-preregistration-2026-12-08.md`):

- **Answered:** prompts ending `end_turn`, or `max_tokens` with ≥ 1,000 chars of text (unsent prompts count as unanswered).
- **Grounded rate:** fraction of graded inline-backtick paths and identifiers verified in the pinned repo clones.
- **Time:** median wall time per answered prompt (primary speed metric), total wall time, and E0 `ttft` / decode rows.
- Record load average, free memory, and (on macOS) memory pressure at every cell start; load > 4 or Mac pressure ≥ warning
  voids the cell (re-run once). Never compare arms across different machines or sessions.

## Order and stopping

Interleave arms by conversation in one session on one machine under the exclusive timing lock (`~/.goinfer-timing.lock`):
`A B / B A / A B / B A` for two surviving arms (`A B C / C B A / A B C / C B A` for three on a ≥ 24 GB machine).
Difference matched conversation/prompt pairs; do not pool cross-session figures. Stop after one full pass of the 20
prompts per arm; a swap-guard or timing-lock interruption voids that cell and re-runs once.

## Decision rule

Against matched Arm A on the same hardware tier, a candidate **replaces A** for interactive sessions if all three hold:

1. answered ≥ A − 1 (of 20);
2. grounded rate ≥ A − 5 percentage points;
3. median wall time per answered prompt ≤ 0.6 × A.

**Parked** (no switch; register a second run to decide) if (1) and (2) hold and median time is `0.6–0.8 × A`, or if (1)
holds with grounded rate 5–10 points below A and median time ≤ 0.8 × A. **Fails** otherwise. If both B and C pass on a
≥ 24 GB tier, the higher grounded rate wins (ties within 2 points broken by lower median time).

## What each outcome means

- **B or C replaces A on `suite-v1`:** promote as the tier's interactive default (`config.toml` + ADR in
  `docs/design/DECISIONS.md`), and register a paired E1 edit-task screen (`bundle-v1`, `tool_choice: "any"`, tracking
  post-check `NoToolCall` resends in `internal/loop/loop.go:Session.Run`) before changing the code-editing default.
- **Parked:** A stays; register a follow-up run (or isolate `-reasoning-effort` / KV precision) before any switch.
- **Both fail (or drop at Step 0 / E0):** A (`Qwen3.6-35B-A3B`) stays; commit the negative result with full provenance.

## Step 0 observations (2026-12-22, RTX 2070 SUPER 8 GB)

Measured on an RTX 2070 SUPER (8 GB VRAM, 62 GiB host RAM, NVIDIA driver `620.70.06`), `goinfer-serve` at `1c0f182d7`,
`tack` at `a4b142b`, reading from fast local NVMe (`~/models`):

- **Fit gate (`tack eval models -fit-only`, `VERDICT: PASS — 2 of 2 arms`):**
  - **Arm B (`Inkling-2-Mini-UD-Q2_K_XL.gguf`, `-backend cuda -moe-cache-experts`):** admitted at `-ctx 16384`
    (`cuda-resident (int4)`, `3.01 GiB` f16 KV, `1.34 GiB` resident non-expert weights; `-ctx 32768` refused at `6.19 GiB`
    KV vs `6.04 GiB` free VRAM).
  - **Arm C (`Muse-Glimmer-1.5-30B-INT4-Q4_K.gguf`, `-backend cuda`, `expect_fallback = "cpu"`):** fell back to `cpu (q4k)`
    as expected at `-ctx 32768` in 3.5s (`14.44 GiB` dense weights vs `7.08 GiB` free VRAM).
- **Arm B E0 (`tack eval models`, `-ctx 16384`, exclusive timing lock, load avg 3.36, 58 GiB RAM available, 50°C GPU;
  aborted mid-smoke after surfacing a `tack` SSE timings unmarshaling bug):**
  - `goinfer-serve check` exited `1` with **3 of 14 checks FAILED** (`tools, selection`: 1/4 among 11 tools;
    `structured output`: `{"type":"integer"}` → `0`, want `366`; `stop sequences`: empty text reply; `tools, agent request`
    skipped because 5,601 tokens at 24 tok/s prefill exceeded `-agent-budget 1m0s`; `shared preamble reused` skipped:
    one KV slot). Tool-call plumbing (`tools, OpenAI`, `tools, harness-scale`, `tools, harness, Messages`, `tools, forced call`)
    passed.
  - Smoke run 1 scored `0/20` due to a `tack` wire bug (`wireTimings` declared `*int` while `goinfer-serve` emits
    fractional `*float64` milliseconds such as `18077.279` and `0.001`), even though Inkling 2 Mini emitted
    `stop_reason: "tool_use"` on each task. Prefill ran at ~24–27 tok/s (`18.0s` per 493-token smoke prompt; `109.1s` on
    the ~2,000-word check prompt) with `kv.reused = 0` despite `kv.match = 483`, and decode ran at ~22–26 tok/s at `-ctx 16384`.
- **Arm B E0 re-run after PR #350 (`tack` `7b0136e`, `goinfer-serve` `1c0f182d7`, 2026-12-22 22:32 – 2026-12-23 03:48 PST,
  5h 16m, exclusive timing lock, load avg 5.00 on 16 cores, 58 GiB RAM available, 7,360 MiB free VRAM, 49.2°C GPU):**
  - `fit`: admitted at `-ctx 16384` in `5.68s` (`cuda-resident (int4)`, `3.01 GiB` f16 KV, `1.34 GiB` weights); peak
    footprint `10.62 GiB` RSS (`11,403,616,256` B), `7,383 MiB` VRAM.
  - `check`: identical **3 of 14 checks FAILED** (`exit 1`: `tools, selection` 1/4, `structured output` `0` vs `366`,
    `stop sequences` empty reply).
  - `smoke` (greedy, `temp = 0`): **20/20 on both runs (`[20, 20]`), 0 malformed, 0 unstable** — confirming the first
    run's `0/20` was entirely `tack`'s `*int` timings parser bug and that Inkling 2 Mini clears the tool-calling smoke
    bar.
  - `ttft` & `decode`: **void** (`0` streamed text/thinking deltas within `16` tokens on all 36 `ttft` requests and `0`
    streamed chars across `256` generated tokens on all 3 `decode` reps). With `"thinking": {"type": "disabled"}`
    (`probe_thinking = false`), `Thinking effort level: 0` did not prevent Inkling 2 Mini from entering
    `<|content_thinking|>` on open prompts, and `goinfer-serve` dropped the reasoning tokens from the SSE stream (the
    same behavior behind `stop sequences` returning `""` in `check`). Wall-clock request timestamps measured prefill at
    ~21.5 tok/s at `4096` (~190s), ~19.4 tok/s at `8192` (~422s), and ~17.3 tok/s at `15352` (~890s), with `append`
    matching `cold` (~854–894s at `15352`, confirming zero KV prefix reuse across turns); each `decode` rep generated
    `256` tokens in ~9–10s (~25–27 tok/s).
  - Under the pre-registered `gradeArm` rule, 3 failed `check` rows grade `Inkling-2-Mini-UD-Q2_K_XL` as **`fail`** for
    E0 (`verdict: "void"` overall due to the `ttft`/`decode` thinking-drop gap; eligibility requires `check` exit 0 and
    `parked` allows at most 1 failed row). Arm B drops before `suite-v1`, and `Qwen3.6-35B-A3B` remains the 8 GB CUDA
    tier's default.
