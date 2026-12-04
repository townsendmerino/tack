# Proposal: S1, the summarizer writes statements

Status: **decided**, 2026-12-04 (Francis: the proposed choice on all three; ADR-012). Built, behind its setting;
M1 ran the same day and its rule says drop (`docs/measurements/m1-summary-statements-2026-12-04.md`); the owner kept it as an
opt-in, off by default. This settles what
`proposal-statements-and-sources-2026-12-01.md` §4 left open, after M0's repeat found 6 of 30 vanished lines lost
(`docs/measurements/m0-summary-lines-2026-12-03.md`).

## What changes

Today each summarizer call writes the whole summary body again, and a line it leaves out is gone. With
`[run] summary_statements` (off by default, and an error without `summarize`), the call says only what to change, and tack
edits the body. **A line nobody names stays, byte for byte.**

- **What the model sees:** the previous body with each line numbered, then the next turns, in today's chunks.
- **What it answers:** one forced call of one tool, `update_summary`, with three lists, any of which may be empty:
  - `add`: a heading and a line;
  - `change`: a line's number and its new text;
  - `end`: a line's number.
- **What tack does:** it checks each statement, applies the good ones, drops and counts the bad ones, and writes the seven
  headings itself. A statement is bad when its line number or heading does not exist, its text is empty, or it adds a line
  the body already has.
- **When the call fails,** or every statement in it is bad, the previous body is kept, as today.

Everything around the body is as it is: the user's messages word for word, the anchor list, the triggers, re-retrieval, and
the `compaction` event, which logs the resulting body. So there is no protocol change, and `loop.Rebuild` replays it unchanged.

## Three decisions

**1. How long may the body get?** Proposed: **6,000 bytes**, about 1,500 tokens, or 9% of a 16k window.
- In the repeat's 78 summaries the body's median was 3,466 bytes and the largest 6,104. If no line had ever ended, one session's
  would have reached about 20,100, so a limit is needed.
- Over it, tack drops the oldest "Done" lines, then the oldest "Files" lines. It never drops a line under another heading.
- A body still over the limit then is kept: the existing check, that a summary is smaller than what it replaces, still holds.

**2. Must a `change` or `end` quote its evidence?** Proposed: **only under "Constraints" and "Decisions"**, where a wrong
ending costs most. Code checks that the quote is in the turns just read, word for word.
- §4 asked for a quote everywhere. But "In progress" and "Next steps" are meant to turn over: 231 of their 512 lines were
  gone by the next summary. A failed quote there would leave finished work listed as still to do.
- "Goal" can be changed but not ended, and needs no quote.

**3. Must a new line's paths and symbols be ones tack has seen?** Proposed: **not in the first build; count them.** §4 drops a
statement naming a path or symbol found in neither the turns nor the previous body. The patterns that find symbols also match
ordinary words, so the check could drop true lines. The count says whether it is worth having.

## How we will know it works (M1)

On the repeat's logged stretches, both ways of writing run on the same model, with the same turns as input:
- **lines lost,** read by hand as in M0, 30 from each way;
- **stale lines kept,** which is the new risk: 30 lines that S1 carried over, each marked still true or not;
- reply tokens, failed calls and dropped statements.

It needs the 35B on nobara for a timed-lock run of an hour or two. It decides only whether S1 is worth keeping behind its
setting. It is not a pass-rate screen, and `summarize` itself stays off by default.

## Size

One pull request for the code: `internal/loop/statements.go` for the numbering, checking and applying, which is pure and
tested without a model; a branch in `Summarize`; the setting; and DESIGN §7.6. M1's mode of `tools/summarycheck` is a second.
