# E1 C18 tier 1: code mode with a line naming run_script, tasks 1, 4 and 8 (2026-12-01)

<!-- citations-at: dbf8f4d -->

**Verdict: tier 1 fails, 0 of 3 runs meet the criterion; 2 were needed. Code mode stops for good.** The system prompt
ended with the registered line naming `run_script`, in every request of every run. The model never called the tool.
The registration is §24 of `e1-calibration-preregistration-2026-10-18.md` (Amendment C18, committed in dbf8f4d before
any run), and Francis's decision of 08:17: if this fails, code mode stops for good.

## What ran

- **Arm:** B only: bundle-v1's seven (`fit_window`, `stop_repeats`, `result_notes`, `instructions_head`,
  `refuse_duplicate_edits`, `verify_done`, `edit_tolerances`) plus `code_mode` and `code_mode_hint`, with
  `profile = "none"`. Each config was checked for those nine and no other lever.
- **The line,** as registered, ending the system prompt:
  > - To look at several files or searches at once, write one run_script that calls them and prints only what matters.

  The request dumps show it as the system prompt's last line in every request of every run; only `loop.New`
  writes the system prompt. It is set in `core.build`, which every session goes through, a `task` subagent included,
  so a subagent with `run_script` gets the line as well.
- **Build and server:** tack dbf8f4d, built clean from a pinned clone on both machines. goinfer v0.24.1 on nobara,
  Qwen3.6-35B-A3B `q4_k_m` at `-ctx 16384`, `-moe-cache-experts`, thinking off, `cuda-resident (int4)`. The 30-minute
  cap, snapshots on.
- **When:**
  - The start lost one race at 08:50: another session's timed run took nobara seconds after it was free. No run began.
  - The watcher retried, and the cell check at 08:55 was clean: nobara's load 3.79, the Mac on AC, its 1-minute load
    2.68.
  - The tasks ran in order, from 08:55 to 09:03.
  - Another session compiled on the Mac outside the timing lock from about 08:57 to 08:58, during task 1 (reported by
    aikit's coordinator). The registered rule voids a cell only for heavy load on the server at its start, so task 1
    stands. Its outcome is a choice of tools, not a time.
- **Files:** `~/tack-runs/e1/c18-tier1-2026-12-01/`:
  - `launch.sh`, `launch.log`;
  - `wait-and-launch.sh`, `wait.log`;
  - `s1/runs/`, and `s1/scripts.txt` for the per-run counts.

## The read (§24, the tier-1 rule of §23.2)

| task | tests | stop | requests | requests carrying the line | `run_script` calls | script errors | backstop stops | meets |
|---|---|---|---|---|---|---|---|---|
| 1 | fail | `window_full` | 19 | 19 of 19 | 0 | 0 | 0 | no |
| 4 | fail | `repeat_loop` | 16 | 16 of 16 | 0 | 0 | 0 | no |
| 8 | pass | `done` | 8 | 8 of 8 | 0 | 0 | 0 | no |

`run_script` calls per run, the added mechanism metric: 0, 0, 0. The calls the model did make:

| task | read | grep | glob | bash | edit | done |
|---|---|---|---|---|---|---|
| 1 | 14 | 5 | | | | |
| 4 | 13 | 1 | 2 | | | |
| 8 | 3 | 1 | | 2 | 1 | 1 |

## What it says

- **Naming the tool in the system prompt did not change what the model reaches for.** With the tool listed and a line
  saying when to use it, the 35B explored call by call in all three runs, as in C17 (§23.4), where it had the tool
  without the line.
- **Tests:** task 8 passed and 1 and 4 failed. Those are reported, not judged. Code mode never ran, so they say nothing
  about it.

## What follows

Code mode stops for good, by Francis's decision of 08:17. `code_mode` and `code_mode_hint` stay as settings, off by
default, and stay arm settings so C17's and C18's arms can be re-run as registered. No screen is prepared.
