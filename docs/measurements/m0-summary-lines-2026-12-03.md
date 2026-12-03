# M0: what the compaction summary's rewrites lose, on C12's logs, 2026-12-03

<!-- citations-at: da62cb6 -->

`docs/design/proposal-statements-and-sources-2026-12-01.md` §4 asks whether rewriting the summary at each compaction loses
facts. No model was called. This is ordinary engineering with no registration (ADR-010): it gates building S1, not a setting.

**Reading: 3 of 30 sampled lines are lost, and the reply cap explains 2 of them. S1 waits for a repeat (Francis, 2026-12-03).**
- By the letter of the rule (stop under 3 of 30), 3 lost means S1 is built. Only 1 of the 3 was lost by rewriting, which is
  what S1 would change.
- The cap is fixed in https://github.com/townsendmerino/tack/pull/287. The count is repeated on logs made with that fix, and
  the rule is read again then.

## The count

`go run ./tools/summarycheck -lines -logs ~/tack-runs/e1/c12-2026-11-10/s12 -out FILE` (sample 30, seed 1), each session
counted once: 56 sessions with a summary, 296 summaries (1 with no body), 239 consecutive pairs.

| heading | lines | absent from the next, as written | absent, whitespace and case folded |
|---|---|---|---|
| Goal | 239 | 24 | 24 |
| Constraints | 1087 | 42 | 42 |
| Done | 1833 | 386 | 386 |
| In progress | 721 | 385 | 384 |
| Decisions | 782 | 173 | 173 |
| Files | 2139 | 110 | 110 |
| Next steps | 742 | 361 | 357 |
| all | 7543 | 1481 | 1476 |

An absent line is not a lost one: most were reworded or superseded, which is why 30 were read.

## The 30 lines read

Claude read each line against the next summary's body. Francis ruled on the close calls.

| line | heading | verdict |
|---|---|---|
| 14, "4. Run `go test ./" | Next steps | lost: the next summary was cut off inside its step 1 |
| 26, "Run tests to ensure compliance." | Next steps | lost: the next summary was cut off as its Next steps began |
| 27, `pull/digest_cache_test.go` | Files | lost by the rewrite: neither summary's call reached the cap |
| the other 27 | | replaced |

**A correction.** Line 24 was first put to Francis as having dropped "missing vision configs", and he ruled it lost on that
description. The next summary has those words; it dropped only the aside "(CPU, Metal)". It is counted as replaced.

## The reply cap

The summarizer's requests are logged as request 0 with their output tokens. 91 of 320 calls stopped at the 1,024-token cap,
and so did the last call of 88 of 296 summaries (30%), in 25 of 56 sessions. The headings check passes such a body, because
only the end of the last heading, Next steps, is missing. The median reply was 869 tokens. The logs do not show how long the
capped replies would have run.

## What this does not say

- 30 lines is a small sample: 1 lost by rewriting could be a rate well above or below 1 in 30.
- One reader marked the lines, and that reader got line 24 wrong the first time.
- Nothing here says whether a lost line changed a run's result. C12 did not show that `summarize` helps, and it stays off.

The sample and the count are on the Mac in `~/tack-runs/e1/m0-2026-12-03/`.
