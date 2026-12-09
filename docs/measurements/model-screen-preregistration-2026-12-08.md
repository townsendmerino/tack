# Model screen for interactive sessions on nobara: registration (2026-12-08)

<!-- citations-at: tack 3f97d3a, goinfer 24f3f7604 -->

**Status: registered 2026-12-08 (owner: thresholds agreed); amended before any arm ran ("Amendment 1"); G10 landed in goinfer 3dc3d21bb** (`docs/briefs/goinfer-g10-turn-boundary-reuse.md`), so that every arm runs on a build that keeps the prefix across a new question (owner, 2026-12-08). It settles a direction (which model the daemon's sessions use on nobara), so it is
registered before any run (CLAUDE.md, "Rigor matched to stakes"). The desk survey behind the arms is in "Why these arms".

**Result (2026-12-09):** `docs/measurements/model-screen-2026-12-08.md`. C was dropped at step 0; the screen was stopped
after 10 of the 20 prompts, with B at none answered and A at 7, so the rule below was not applied; A stays.

## Question

Does a model that prefills faster than Qwen3.6-35B-A3B answer the driven suite as well, in less time?

## Arms

All on nobara's RTX 2070 SUPER, from `~/models` (`q4_k_m` for A and B), goinfer at one pinned build that includes G10, tack at one pinned build with
`interactive-v1` (which includes `summary_in_context`, PR 308), window 32,768.

| arm | model | known on nobara |
|---|---|---|
| A, incumbent | Qwen3.6-35B-A3B, `-moe-cache-experts` | E0 20/20; prefill ~110–150 tok/s; decode 51 |
| B | Qwen3-8B | E0 19/20 at 16k; prefill ~560 tok/s; decode 79; **32k fit not known** |
| C | Arcee AFM-4.5B (bf16 safetensors, goinfer's int4 CUDA sidecar) | nothing measured; ChatML tools; weights and sidecar on nobara since 2026-12-07 |

## Step 0: admission (cheap, before anything timed)

- **Fit:** goinfer's fit-only load of B and C at 32,768. An arm that is not `cuda-resident` at 32,768 (KV spill to SSD
  allowed if goinfer admits it) is dropped, and the screen goes on without it.
- **E0 smoke** for C, as `e0-preregistration-2026-10-16.md` defines it; under 17/20 on either run drops it.
- **C's files:** copied to `~/models` on 2026-12-08 (see Amendment 1); nothing needs downloading.

## Amendment 1 (2026-12-08, owner, before any arm ran)

Step 0 on goinfer 3dc3d21bb and tack fe20d85 refused both candidates at 32,768 with f16 KV (4.64 GiB of KV each): B
had 2.82 GiB free beside its weights, C 4.67 GiB less 279 MB reserved. By the rule above both drop. The owner chose to
amend instead:

- **B** runs at 32,768 with `--kv i8` (half the KV bytes; goinfer measured near-f16 quality on a 7B and a measurable loss
  on a 1.5B, `docs/server.md` in goinfer). It is admitted `cuda-resident (int4)`.
- **C** runs at 28,672 with f16 KV: goinfer does not offer `--kv i8` for its family. It is admitted `cuda-resident
  (int4)`. The smaller window makes tack compact sooner; that cost is the arm's own and counts against it.
- **C's files were on the archive disk.** `/srv/models` is `/dev/sdb1`, not the NVMe that holds `~/models`, as the line
  above had said. The model and its sidecar were copied to `~/models` before step 0.
- **E0 for C** runs at 28,672. The decision rule, measure and order are unchanged.
- **Thinking is off for every arm:** tack starts each turn with thinking disabled (`internal/loop/loop.go:Session.Run`, the
  wire's `"thinking":{"type":"disabled"}`), so the server's default does not apply.

## Measure

`tools/drivesessions` with `suite-v1.txt` (4 conversations, 20 prompts), plan mode, `-turn 20m`, one run per arm.

- **Answered:** of the suite's 20 prompts, those whose last reply ends `end_turn`, or `max_tokens` with at least 1,000
  characters of text. A prompt never sent (its conversation stopped early) is not answered.
- **Grounded rate:** `tools/gradeanswers` (rules in its `classify` and `repo.grounded`; amended 2026-12-08, before any
  arm ran, to state them exactly). Over the answered prompts, the inline-backtick spans outside fenced blocks:
  - skipped: a span with a space or starting `-` (a command or flag), and a plain lower-case word (`search`);
  - a **path** contains `/` or ends in a source extension; a `:line` suffix and `./` are dropped. It is grounded when a
    tracked file or directory is it or ends in `/`+it, or else when its text occurs in a tracked file (an import path);
  - an **identifier** matches `[A-Za-z_][A-Za-z0-9_.]*`, has 4+ characters and an upper-case letter, digit, `_` or `.`;
    a trailing `()` is dropped. It is grounded when each dot-separated part occurs as a whole word (`git grep -w`'s
    sense) in a tracked text file, so `Index.searchCore` matches a method `searchCore` on `Index`;
  - the prompts that ask for a plan (`ken-search-path` 4 and 5, `tack-compaction` 6) count toward answered, but their
    spans are not graded: a plan's new names are meant not to exist yet.

  The grader reads only the manifest, the events and the clones; it never sees which arm wrote an answer.
- **Time:** median wall time per answered prompt, and the run's total.
- Each conversation records load average and free memory at its start; a conversation started at load over 4 is void
  and re-run once.

## Decision rule

Let A's figures be the bar. A candidate **replaces A** if all three hold:
1. answered ≥ A's − 1;
2. grounded rate ≥ A's − 5 points;
3. median time ≤ 0.6 × A's.

**Parked** (no switch; a second run decides) if 1 and 2 hold and median time is 0.6–0.8 × A's, or if 1 holds and the
grounded rate is 5–10 points under A's. **Fails** otherwise. With both B and C passing, the higher grounded rate wins.
One run of 20 paired prompts cannot resolve small differences; the margins are set wide for that reason, and nothing
inside them is read.

## Order and stopping

Conversations alternate arms, A B C / C B A / A B C / C B A by conversation, so a slow afternoon does not fall on one
arm. A run that the swap guard or the timing lock interrupts is void and re-queued once. The screen stops after one run
per arm; a parked result is a new registration.

## What each outcome means

- **B or C replaces A:** it becomes nobara's model for the daemon's sessions (a config change and an ADR).
- **Parked:** a second run, registered then.
- **Both fail:** A stays; the time goes to goinfer's G10 (`docs/briefs/goinfer-g10-turn-boundary-reuse.md`) and prefill.

## Expected wall time

A about 2 hours (2 h 15 min on 2026-12-07, before PR 308), B and C about 30–60 minutes each: about 3.5–4.5 hours on
nobara by day, through the timing lock.

## Why these arms

goinfer's additions of 2026-12-07 are mostly base or tiny models, too large for 8 GB, or a chat template goinfer gives no
tools (GLM's). Qwen3.5-9B decodes faster than A but prefills no faster (~113 tok/s at 32k), so it would not help. gemma-4
E4B passed E0 at exactly the bar (17/20) and is left out; it can be added by amendment before the run.
