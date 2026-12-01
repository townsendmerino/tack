# E1 C17 tier 1: code mode on the 35B, tasks 1, 4 and 8 (2026-12-01)

<!-- citations-at: d89302d -->

**Verdict: tier 1 fails. 0 of 3 runs meet the criterion; 2 were needed.** In no run did the model call `run_script`.
The tool was in the tool list of every request it was sent. Under §23.2 of `e1-calibration-preregistration-2026-10-18.md`
(Amendment C17, committed in d89302d before any run), code mode stops here, and no night screen is prepared.

## What ran

- **Arm:** B only: `fit_window`, `stop_repeats`, `result_notes`, `instructions_head`, `refuse_duplicate_edits`,
  `verify_done`, `edit_tolerances`, and `code_mode`, with `profile = "none"`. Each run's config was checked for those and
  no other lever.
- **Build and server:** tack d89302d, built clean from a pinned clone on both machines. goinfer v0.24.1 on nobara,
  Qwen3.6-35B-A3B `q4_k_m` at `-ctx 16384`, `-moe-cache-experts`, thinking off, `cuda-resident (int4)`. The 30-minute
  cap, snapshots on.
- **Files:** `~/tack-runs/e1/c17-tier1-2026-12-01/`.
  - `launch.sh` and `launch.log` are the first launch; `launch-resume.sh` and `launch-resume.log` are the resume.
  - `s1/runs/` holds the runs, and `s1/scripts.txt` the per-run counts.

### How the three runs came to be run

- **Task 1** ran at 07:23 PST, after a clean cell check: nobara's load 0.70, the Mac on AC. After it, the first
  launcher stopped. Its check for "another lever" rejected the `profile = "none"` line the pilot writes into every
  config since profiles landed. The check came from C15's tier-1 launcher, written before profiles existed. Task 1's
  config was the registered arm exactly, so its run stands.
- **Tasks 4 and 8** were resumed into the same run directory, in the registered order, each after its own cell check. The
  resume launcher requires `profile = "none"` instead of refusing it, and scores task 1 with the others.
  - The resume's first try (07:35) stopped before any run: the Mac had gone onto battery, and a run on battery is void.
  - A watcher started it once the Mac was on AC. Task 4 started at 07:49 and task 8 at 07:53; the last finished at
    07:57.
  - At task 4's cell, the Mac's 1-minute load was 15.17, from a gate run of this session's (`touched`). The pilot
    records the Mac's load but voids a cell on the server's load (0.66 here), so the cell stands, as registered.

## The read (§23.2)

| task | tests | stop | requests | `run_script` calls | script errors | memory backstop stops | meets |
|---|---|---|---|---|---|---|---|
| 1 | pass | `done` | 22 | 0 | 0 | 0 | no |
| 4 | pass | `repeat_loop` | 29 | 0 | 0 | 0 | no |
| 8 | fail | `repeat_loop` | 19 | 0 | 0 | 0 | no |

**The tool was offered.** Every messages request in the three runs listed `run_script` among its tools: read, glob,
grep, edit, write, bash, done and run_script, as the pilot's request dumps show. The model used the tools it always
does:

| task | read | grep | glob | bash | edit | done |
|---|---|---|---|---|---|---|
| 1 | 10 | 3 | | 6 | 2 | 1 |
| 4 | 21 | 3 | 1 | 3 | 1 | |
| 8 | 11 | 7 | 1 | | | |

No run met the memory backstop, so none is void.

## What it says

- **The 35B does not reach for `run_script` on its own.** It has the tool, with its schema and description, and it
  explores call by call as before. §23.2's first condition, that the model calls the tool at all, fails in every run.
  The second, how often scripts error, could not be read.
- **Tests passed in tasks 1 and 4 and failed in task 8.** Those are reported, not judged, and they are B's bundle as in
  earlier screens. They say nothing about code mode, which never ran.

## What follows

Under §23.2, code mode stops before a screen. `code_mode` stays off and stays an arm setting. Questions this leaves open,
for the owner:

- **Telling the model about the tool.** A sentence in the system prompt, or a worked example in its description, could
  make the model use it. That is a change to the fixed prompt and would be a new candidate, with its own tier 1. The
  records so far say text nudges go unheeded by Qwen3-8B (`e1-calibration-c6-status-2026-10-21.md`). Whether the same
  holds for the 35B was not tested.
- **A model trained to write code to act** may use it where the 35B does not.
