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

Not run yet.
