# Task: loop lessons from CodeAF (2026-12)

> **Status: open; each item built so far says so under its heading.** Francis asked what tack's loop could learn from CodeAF
> (`github.com/Agent-Field/CodeAF`, Apache-2.0). This is that read, saved at his request. CodeAF was read at `319ad6e`
> (2026-12-18) and tack at main `4e01d2d`. "Checked" below means read in tack's tree at that commit. CodeAF's side is its
> source and comments only: nothing of CodeAF's was run, and its benchmark figures are its own.
>
> Ideas are taken, not code. If any CodeAF code is ever copied, it needs its Apache-2.0 notice.

## 0. What was read

CodeAF's benchmark result comes from one part of it, `senior-dev` (`internal/seniordev`), not from its planner, worker
and checker crew. `senior-dev` is:

- **One agent in one context.** Its prompt (`internal/seniordev/baked/agents/coder.md`) says there is no planner, no
  reviewer and no subagent.
- **Small stages around the model that do not think** (`internal/seniordev/app/solo.go`): write the request to a file
  verbatim, capture the tree when the model submits, run the project's own build and tests, and record what the model
  claimed apart from what the harness saw.
- **A verification package** (`internal/verify`) that reads the project's tests before and after the work and subtracts.

## 1. What the read says about tack's design

- **It supports two decisions already made.** The handoff was stopped on 2026-11-30 and `subagents` is off. The
  best-scoring part of CodeAF has neither.
- **It refuses small windows.** `internal/seniordev/app/window_check.go:tinyWindowTokens` is 32,768: `senior-dev` will
  not start on a window that size or smaller, because it compacts at 60% of the window and says a smaller run spends its
  budget re-reading. C8 saw the same pattern at 16k and 32k (DESIGN §17.1). This is evidence for ADR-008 to weigh, not a
  result of tack's.
- **A head-to-head needs a larger window than E1 uses.** CodeAF against tack on Qwen3.6-35B-A3B cannot run at 16k or
  32k. See §5.

## 2. The candidates

Each is a `[run]` setting, off by default, unless it says otherwise. A measured profile is never edited, so anything
adopted goes into a new profile name.

### L1. A baseline before the first change (M; registered screen)

- **CodeAF:** `internal/verify/baseline.go` and `photograph.go` take one reading of the project's tests before the job's
  first change. Every later reading is subtracted from it, so only failures the work caused count. The reading is scoped
  to tests near the change before it is timed (`scope.go`), has a share of the wall (`reading.go:WallShare`, an eighth),
  and when it cannot be taken it records why.
- **tack (checked):** preflight only builds (`internal/tools/buildcheck.go:BuildCheck`). `verify_done` counts any
  `go test` as a verification whether it passed or failed (`internal/loop/verify.go:IsVerification`). `tack fix` runs
  its one named test first, which is a baseline of one test.
- **Proposal:** when `done` is called on an edit task, the harness runs the tests of the packages the session touched,
  and the same packages on the tree as it was before the session, and reports only the difference in the `done` result.
  The before-tree can come from the snapshot the session already holds (§6.8), so no run is spent before the model
  starts. That design is not checked against `internal/snapshot`; the registration settles it.
- **In E1** the oracle's tests come from the fix commit after the run, so this cannot change a grade directly. It can
  only send the model back for another round, which is what the screen would measure.

### L2. The harness's own check after `done`, in `tack run` (S to M; registered screen)

- **CodeAF:** an accepted `submit` freezes the tree inside the tool call (`internal/seniordev/tool/submit.go`). The
  harness then runs the project's build and tests itself. The model's claim and the harness's reading are separate
  records. A run that stops without submitting gets at most two follow-ups (`solo.go:soloMaxNudges`), and each carries
  facts the harness read from the tree, such as "the tree is byte-identical to the starting commit".
- **tack (checked):** `tack fix` re-runs the test after the session and compares the test files (`cmd/tack/fix.go`).
  `tack run` shows the last verification's command and exit status at `done` but does not run anything itself.
- **Proposal:** give `tack run` on an edit task the same shape: after `done`, the harness runs the workspace's check
  (`[[verify]]`, else Go's), and a red result returns to the model once, with the failing output, before the turn ends.
  L1 supplies what "red" means.

### L3. A first working version early, and a reserved last turn (S; registered screen)

- **CodeAF:** the prompt says to write a first working version early and then improve it, "so the tree always holds
  something usable if time runs out". The run reserves a bounded last turn to land the work
  (`solo.go:soloLandingTurnTimeout`).
- **tack (checked):** no equivalent found in `internal/loop/prompt.go` or `budget.go`.
- **Why it is first in §3:** C8's commonest failure is reading until the window is full with no edit (DESIGN §17.1).
- **Constraints:** the sentence must fit the fixed-prompt budget. A "last turn" for tack is keyed on the window and the
  request budget, not on time, and its text goes in the tail (append-only context).

### L4. Keep error lines when a result is cut (S; ordinary engineering)

> **Status 2026-12-19: built** (townsendmerino/tack#337) behind `[run] keep_error_lines`, off by default, in no profile.
> A failure message of several lines (under a `go test` message or a Rust panic) is kept as one, as far as the share
> reaches. A first or last line too long for its part is shown in part, the one case where a cut divides a line.

- **CodeAF:** `internal/seniordev/session/outputoffload/outputoffload.go:ExtractRelevant` keeps the first 20 lines, the
  last 40, and every line in between that looks like an error, with repeated lines dropped.
- **tack (checked):** `internal/loop/fit.go:wholeCut` keeps a head and a tail by bytes, with a `read_output` handle.
  A failing assertion in the middle of a long test run is cut.
- **Note:** this changes the bytes a model sees, so the E1 runners keep pinning their own settings and a registered arm
  re-runs as it did.

### L5. A loop guard that sees short cycles, and a warning before a budget ends (S; ordinary engineering, behind a setting)

> **Status 2026-12-19: built** (townsendmerino/tack#339) behind `[run] stop_cycles` and `[run] budget_warning`, each off by default, in no profile.
> `RepeatGuard` alone does stop an A-B-A-B with unchanged results, at its 17th call; `stop_cycles` stops it at its 6th.
> A command that rewrites a file itself (`sed -i`) does not count as a change.

- **CodeAF:** `internal/seniordev/session/loopguard/loopguard.go` stops a run that cycles through a short sequence of
  actions (a period of up to four, seen twice), and warns once at 80% of a budget.
- **tack (checked):** `internal/loop/repeat.go:RepeatGuard` counts unchanged repeats of one identical call, with a limit
  of 8. A-B-A-B never trips it unless each call's result is also unchanged. No warning before a budget trips was found.
- **Constraint:** the replay of captured runs uses `RepeatGuard`, so a cycle rule is a new setting, not a change to
  `stop_repeats`.

### L6. A verification heading in the summary (S; goes with the interactive profile's measurement)

- **CodeAF:** `internal/seniordev/session/compaction/core.go:SummaryTemplate` has five fixed headings. One is
  Verification: exact commands, exit codes and error strings. The task is not summarized; it is re-pinned verbatim.
- **tack (checked):** `internal/loop/summary.go:SummaryHeadings` has seven headings and none is for verification. tack
  already passes the task to the summarizer whole and keeps an "Anchors (exact)" section, so most of this exists.
- **Proposal:** try a Verification heading when the interactive profile is measured. Not worth its own screen.

### L7. Say why a command died (S; ordinary engineering)

> **Status 2026-12-19: built** (townsendmerino/tack#338) behind `[run] death_notes`, off by default, in no profile: the stall note and the
> repeated-failure note. No out-of-memory note: the shell learns only the signal that ended a program.

- **CodeAF:** its shell tool tells the model when a command stalled (no output before the timeout, "a larger timeout
  alone" will not help), was killed for memory, or is the same failing command for the third time
  (`internal/seniordev/tool/shell_feedback_test.go`).
- **tack (checked):** `internal/shell/shell.go` says a command ran past its timeout and was killed, and
  `internal/shell/envfail.go` classifies environment failures. Stall and repeated-failure notes were not found.

## 3. Order

1. **L4, L5, L7** as ordinary engineering: red-first tier-0 tests, `touched`, `lint`, a pull request each.
2. **L3** as the first screen, on Qwen3.6-35B-A3B: it is the cheapest and aims at the commonest failure.
3. **L1 with L2** as one screen after it, since L2 has no meaning of "red" without L1.
4. **L6** with the interactive profile's measurement.

Each screen gets a registration of about one screen (question, metric, threshold, stopping rule, what each outcome
means) and its wall time stated before it runs.

## 4. Not taken

- **Compaction at 60% of a large window.** tack's 16k design has no room for it.
- **The crew, model routing and spend limits.** They solve problems of hosted models.
- **The checklist file as a gate.** `submit` refuses without `.senior-dev/checklist.md`. tack has a `todo` tool; a
  required checklist costs window and requests a 16k run does not have. Revisit if ADR-008 moves the design to a larger
  window.
- **CodeAF's benchmark figures.** 54.9% is its own run on a hosted model with three hours a task.

## 5. The head-to-head (separate decision)

tack has never been measured against another agent on the same model (README, "What has not been measured"). CodeAF
makes that possible on the 12-task calibration set with Qwen3.6-35B-A3B on nobara, with these conditions:

- a window above 32,768, which CodeAF requires, with tack run at the same window;
- CodeAF's telemetry turned off and no hosted provider configured, so the run stays local;
- a registered rule before the run, since the result would settle a direction.

Whether nobara's card admits the 35B above 32k is not checked; goinfer's planner answers it.

## 6. Decisions for Francis

1. Build L4, L5 and L7 now as ordinary engineering?
2. Register and run the L3 screen, then L1 with L2?
3. Run the head-to-head of §5, and at which window?
