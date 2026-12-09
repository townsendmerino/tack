# Model screen for interactive sessions on nobara: result (2026-12-08)

<!-- citations-at: tack d43572d, goinfer 4e4ef31cd -->

**Status: read 2026-12-09. The screen was stopped before its registered end, so the registered rule was not applied;
this records what ran and what was decided.** Registration and its amendment:
`docs/measurements/model-screen-preregistration-2026-12-08.md`.

**Answer.** Qwen3.6-35B-A3B stays as nobara's model for the daemon's sessions. Arcee AFM-4.5B was dropped at step 0 by
the registration's own rule. Qwen3-8B answered none of the 10 prompts it was given: every turn ended `repeat_loop`. The
35B answered 7 of the same 10, with all 216 graded references grounded. The owner stopped the screen there
(2026-12-08 14:58 PST), half way through the suite. That is a deviation from the registration, which has no early stop,
and it is set out under "The deviation".

## What ran

- **tack:** `fe20d85`, built from a clean checkout (`~/tack-runs/screen-2026-12-08/src` on the Mac), profile
  `interactive-v1`, window 32,768, thinking off (the registration's amendment).
- **goinfer:** `goinfer-serve` at `4e4ef31cd`, CUDA, sha256
  `fffe16e811941c2e97c9ae727671911e0d95f9a2138e9456f0e75ad2923d04cb`, on nobara (an RTX 2070 SUPER, 8 GB, driver
  620.70.06). It includes goinfer pull requests 1667 and 1671 (G10: the prefix is kept across a new question).
- **Arms:** A, Qwen3.6-35B-A3B q4_k_m, `-backend cuda -moe-cache-experts`; B, Qwen3-8B q4_k_m, `-backend cuda --kv i8`.
  Both at `-ctx 32768`, from `~/models`.
- **Driver:** `tools/drivesessions` with `suite-v1.txt`, plan mode, `-turn 20m`. Grader: `tools/gradeanswers` at the
  same commit.
- **When:** 13:27 to 14:58 PST, under nobara's timing lock. Files: `~/tack-runs/screen-2026-12-08/` on the Mac (run
  log `screen.log`, one `run-<arm>-<conversation>-1/` a cell) and on nobara (server side).

## Step 0

- **Fit.** At 32,768 with f16 KV goinfer refused both candidates (4.64 GiB of KV each). The owner amended the
  registration before any arm ran: B at 32,768 with `--kv i8` (admitted, 2.32 GiB of KV), C at 28,672 with f16 KV
  (admitted, 3.95 GiB).
- **E0 smoke for C** at 28,672: 2 of 20 on both runs, against a bar of 17. It answered without calling tools. C was
  dropped.

## Two starts

- **First start, void.** 11:28 PST on goinfer `3dc3d21bb` (pull request 1667 alone). Stopped at 11:33, in the first
  cell, at the owner's word: that build prefilled the previous reply again on every request. Its files are in `try1/`.
- **Check before the second start.** On `4e4ef31cd`, a two-question conversation through tack
  (`run-g10-4e4ef31cd/`): the first question took 100.1 s in 4 requests, and the second 3.5 s in 1 request at a prompt
  of 9,379 tokens, so the prefix was reused across the new question.
- **Second start:** the cells below.

## Cells

Conversations alternated arms as registered (A B, then B A). Load average at each cell's start was under 4 (1.69,
2.42, 1.00, 0.85).

| conversation | prompt | A: 35B | B: Qwen3-8B |
|---|---|---|---|
| ken-search-path | 1 | `end_turn`, 432 s | `repeat_loop`, 44 s |
| | 2 | `end_turn`, 343 s | `repeat_loop`, 120 s |
| | 3 | ran past the 20-minute cap (3 compactions) | `repeat_loop`, 62 s |
| | 4 | not sent | `repeat_loop`, 142 s |
| | 5 | not sent | `repeat_loop`, 121 s |
| goinfer-request-life | 1 | `end_turn`, 350 s | `repeat_loop`, 65 s |
| | 2 | `end_turn`, 422 s | `repeat_loop`, 100 s |
| | 3 | `end_turn`, 494 s | `repeat_loop`, 100 s |
| | 4 | `end_turn`, 738 s | `repeat_loop`, 13 s |
| | 5 | `end_turn`, 63 s | `repeat_loop`, 152 s |

| | A: 35B | B: Qwen3-8B |
|---|---|---|
| answered, of the 10 prompts run | 7 | 0 |
| grounded references | 216 of 216 (81 and 135) | none to grade |
| median time per answered prompt | 422 s | none answered |
| wall time of the two conversations | 33 min 20 s and 35 min 36 s | 8 min 12 s and 8 min 14 s |

- **B's turns** made 11 to 40 requests each and then stopped on tack's repeat guard: the model guessed paths and
  called `symbol` and `glob` again with the same arguments.
- **A's three misses** are one turn: the third ken prompt compacted three times and ran past the driver's 20-minute
  cap, and the driver then skipped that conversation's last two prompts.
- A third cell for A (aikit-bm25) had started at 14:53 and was interrupted by the stop. It is void.

## The deviation

The registration says the screen stops after one run of the 20 prompts per arm. It was stopped after 10, at the owner's
suggestion, on the evidence above. So the registered rule has no verdict:

- By arithmetic B could still have met the first condition (answered at least A's count less one) only by answering,
  of the 10 prompts not run, at least 6 more than A did. Nothing in the 10 turns that ran suggests that, but it was
  not run.
- The second and third conditions (grounded rate, median time) have nothing to compare: B has no answered prompt.

What stands is narrower than a verdict: on the 10 prompts both arms ran, B answered none.

## What follows

- **A stays** (owner, 2026-12-09). This is the registration's "both fail" outcome reached by the owner's decision
  rather than by the rule, and no config changes.
- **The time goes to prefill**, as that outcome says. `docs/measurements/prefill-profile-35b-nobara-2026-12-09.md`
  profiles the 35B's sessions and its prefill against llama.cpp; the fix is goinfer's.
- Qwen3-8B with `--kv i8` in plan mode on this suite is not a candidate. Whether i8 KV or the model is at fault was
  not separated: at a 16k window the same model had passed E0 19 of 20 (the registration's arms table).
