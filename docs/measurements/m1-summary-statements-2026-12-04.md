# M1: summaries by rewriting and by statements, on the same turns

**Registered 2026-12-04, before the run.** The design is `docs/design/proposal-summary-statements-2026-12-04.md`.

**Question.** Is S1, the summarizer answering in statements (`[run] summary_statements`), worth keeping behind its setting?

**Run.** `tools/summarycheck -compare` at tack 40e8bb9, on M0's repeat sessions (`m0-summary-lines-2026-12-03.md`) that have two
or more summaries. Each logged summary is written again both ways, each way updating its own body, order alternating. The server
is the repeat's: goinfer v0.24.1, the 35B q4_k_m on nobara, `-ctx 16384`, thinking off.

**Left out:** `runs-day/task-01/A1-1`. Three trials on it changed the statements prompt twice and fixed one bug (a line number
copied into the text). The prompt is fixed from here.

**Read by hand, 30 lines of each kind from each way, seed 1:**
- **lost:** of the lines the next summary lacks, those still true and needed that it says nowhere. As a rate: the sample's share
  times the lines absent, over the lines that had a next summary.
- **stale:** of the lines it kept, those the turns just read made untrue.
- **unsaid:** of the lines one way first wrote, those needed to go on with the task that the *other* way's summary of the same
  turns says nowhere. It is counted against the other way. It was added after the first trial: a way that writes little
  loses little.

The reader is Claude and is not blind to the way: the two write differently enough to tell.

**Rule.**
- **Keep** if the statements' lost rate is at most half the rewriting's, and its stale and unsaid counts are each at most 4 of 30
  above the rewriting's.
- **Drop** if its lost rate is not below the rewriting's, or its stale or unsaid count is more than 8 above.
- **Anything between** is parked and goes to the owner. Reply tokens, failed calls and dropped statements are reported and decide nothing.

It is not a pass-rate screen: whatever it says, `summarize` and `summary_statements` stay off by default.

## Result

Run 2026-12-04, 08:05 to 10:01 PST on nobara: 12 sessions, 71 summaries, each written both ways, no failed job. Read the same
day. **The registered rule says drop:** the statements' lost rate is not below the rewriting's.

**The owner's decision, the same day:** the code is kept as an opt-in. `summary_statements` stays off by default and in no
profile. The rule's reading above is unchanged.

| | rewriting | statements |
|---|---|---|
| lost, of 30 | 1 | 2 |
| lines absent / lines with a next summary | 359 / 1,986 | 115 / 815 |
| **lost rate** | **0.60%** | **0.94%** |
| stale, of 30 | 1 | 0 |
| unsaid, of 30 (counted against this way) | 0 | 5 |
| reply tokens | 75,527 | 25,853 |
| wall | 69 min | 47 min |
| fell back to the body before | 3 | 0 |
| body, median bytes | 3,751 | 2,100 |

Statements: 267 added, 69 changed, 34 ended, 50 dropped as bad, 29 naming something unseen, 14 lines evicted by the limit.

**The margin is thin and the direction is not.**
- The lost rates rest on one line against two. All three lines are paths of files the task must change.
- Not counting paths gives 0 and 0, still drop. Counting both lines I was unsure of (one each way) gives 1.21% and 1.41%, still
  drop. Counting only the rewriting's gives 1.21% and 0.94%, which is parked.
- "Keep" fails on its own second test too: unsaid is 5 above the rewriting's, and 4 was allowed.

**What the reading showed:**
- **There was little loss to fix.** The rewriting lost 1 line of 30, against 6 of 30 in M0's repeat. M0's own rule was to stop
  below 3. The sessions are from M0's repeat, but these summaries were written anew, so the two samples are of different lines.
- **Statements lose by never writing.** Their unsaid lines are the test file to change (twice), a constraint from the task, the
  branch that causes the bug, and the step that fills the new field. Much of what they do write lists what was read.
- **In 12 of 71 statement summaries the Goal is "(none)",** all in two sessions (`runs-night/task-03/A1-2` and
  `task-06/A1-1`). The rewriting always had one. tack keeps the user's messages beside the body, so the task itself is not gone.
- **Rewriting can hold a wrong goal.** In `runs-night/task-08/A1-1` its goal is to investigate the stop markers, where the
  statements' goal names the fix. No sample counts this.

**Lines marked** (numbers in the tool's files, seed 1):
- lost: rewriting 2; statements 17, 21. Unsure, marked no: rewriting 3, statements 13.
- stale: rewriting 24.
- unsaid by statements: 13, 15, 19, 26, 28 of `said-rewrite.txt`. Unsaid by rewriting: none of `said-statements.txt`.

**How it was read:** every sampled line. For lost lines and `said-rewrite.txt`, beside the whole summary. For
`said-statements.txt` and the two kept samples, a line not already settled was checked by searching its summary, or against the
calls and results of its turns, not by reading all the turns. The reader knew which way wrote each line.

Results: `~/tack-runs/e1/m1-2026-12-04/` on nobara and the Mac (`out-full/`, `full.log`); the marks are in `marks.md` on the Mac.
