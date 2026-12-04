# M0: what the compaction summary's rewrites lose, 2026-12-03, repeated 2026-12-04

<!-- citations-at: da62cb6 -->

`docs/design/proposal-statements-and-sources-2026-12-01.md` §4 asks whether rewriting the summary at each compaction loses
facts. No model was called. This is ordinary engineering with no registration (ADR-010): it gates building S1, not a setting.

**Reading: on new logs made with the reply cap fixed, 6 of 30 sampled lines are lost, so S1 goes ahead (Francis,
2026-12-04).** The rule stops under 3. See "The repeat". The sections before it are the first count, on C12's logs.

**The first count: 3 of 30 lost, and the reply cap explains 2 of them, so S1 waited for the repeat (Francis, 2026-12-03).**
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

## The repeat, 2026-12-04

**The logs:** 16 new sessions, C12's tasks 1 to 8 twice each, on its arm B (the bundle plus `summarize`): tack `e60414a`,
which has the cap fix, goinfer v0.24.1, the 35B q4_k_m on nobara at `-ctx 16384`. They were made to be read, not timed.
- A first try on 2026-12-03 at 15:45 lost nobara's lock to another job and ran nothing.
- `go clean -cache` was run on the Mac beforehand, for disk space.

**The cap no longer cuts anything:** the longest of 82 logged replies was 1,629 tokens, the median 913.5, against a cap of
2,048. 25 of them were over the old cap of 1,024.

**The count:** `go run ./tools/summarycheck -lines -logs ~/tack-runs/e1/m0b-2026-12-03 -out FILE` (sample 30, seed 1):
15 sessions with a summary, 78 summaries (0 with no body), 63 consecutive pairs.

| heading | lines | absent from the next (as written, and folded) |
|---|---|---|
| Goal | 63 | 8 |
| Constraints | 334 | 12 |
| Done | 520 | 118 |
| In progress | 207 | 132 |
| Decisions | 231 | 48 |
| Files | 570 | 72 |
| Next steps | 305 | 99 |
| all | 2230 | 489 |

**The 30 lines read:** Claude read each against the next summary's body, and Francis accepted the six as lost.

| line | heading | what the next body lacks | in the anchor list? |
|---|---|---|---|
| 2 | Files | `chat/harmony_test.go`, a likely place for the tests | yes |
| 6 | Done | a search for gpt-oss end-of-text settings that found nothing | no |
| 10 | Files | `pull/search_test.go`, seen only in a file listing | yes |
| 17 | In progress | that the other templates do not need the same fix; its Next steps still say to update them "if needed" | no |
| 23 | Files | `cuda/gemma4_graphs_test.go`, one of several search hits | no |
| 24 | Files | `decoder/gguf.go` (GGUF loading) | no |
| the other 24 | | replaced | |

- **The anchor list:** tack copies paths after the body, so the model could still see the files of lines 2 and 10. The rule
  reads the body alone, so they count. Without them 4 are lost, still over the rule. The first count's line 27 was in its
  anchor list too.
- **The sample leans on one session:** 11 of the 30 lines, and 4 of the 6 lost, are from task 8's first run. The other
  sessions lost 2 of 19.

## What this does not say

- 30 lines is a small sample, each time: the rate of loss could be well above or below either count's.
- One reader marked the lines, and that reader got line 24 wrong the first time.
- Nothing here says whether a lost line changed a run's result. C12 did not show that `summarize` helps, and it stays off.

The samples and counts are on the Mac in `~/tack-runs/e1/m0-2026-12-03/` and, with its logs, `~/tack-runs/e1/m0b-2026-12-03/`.
