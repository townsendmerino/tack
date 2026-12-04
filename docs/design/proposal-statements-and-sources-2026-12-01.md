# Proposal: statements, checked sources and evidence for what tack's models write down

Status: **decided**, 2026-12-03 (§7; ADR-010). §3's text is in DESIGN §6.7. M0 has run
(`docs/measurements/m0-summary-lines-2026-12-03.md`), and its repeat said to build S1 (ADR-012). S1 is built
behind its setting. M1's rule says drop it (`docs/measurements/m1-summary-statements-2026-12-04.md`), and the owner kept it
as an opt-in. Read at tack `6dc5c93`.

## 0. The question this answers

A small local model writes two things tack later trusts: the running summary that replaces compacted turns (§7.6),
and, once dreaming exists, the `.agents/knowledge/` pages (§6.7). How does tack keep that writing from losing a fact
or inventing one?

## 1. Where the ideas come from, and how far to trust them

A write-up of PCS, a local long-term-memory app (r/ollama, u/MightyMouse420, "Got Gemma 4 12B to keep reliable
long-term memory locally", November 2026; `github.com/PCS-PersonalContinuitySystem/PCS`), and one reply to it. Three
of its findings bear on tack:

1. **Stop the model rewriting whole memories.** It now writes short statements with sources ("added / changed /
   corrected") and code assembles the memory. Reported: sessions saved 28 to 75 of 82, current facts kept 23 to 81
   of 96.
2. **Hold a claim to its declared sources.** Its reviewer accepted drafts while citing passages the writer had not
   used, mostly the assistant's own sign-offs. Restricting it to the writer's sources: sessions saved 52 to 94 of 96.
3. **Its open error is retiring facts that are still true.** The reply's answer: an "ended" verdict must quote its
   evidence, code checks the quote, and the default is to keep.

**These are design hints, not results.** By the author's own account the histories are fictional, there are a handful
of runs per version, and a separate AI agent wrote the answer keys. It is chat memory, not code, on a 12B model with
a 128k window. Only the post was read, not PCS's code. Nothing below is adopted on the strength of its numbers.

## 2. What exists

**The summary (§7.6): built, off, not shown.**
- `internal/loop/summarize.go:Summarize` reads the stretch in chunks of about 4,000 tokens. For each chunk,
  `internal/loop/summarize.go:summaryRequest` sends the previous body and the chunk, and the model writes the whole
  body again. The new body is kept if it has the seven headings (`internal/loop/summary.go:HasSummaryHeadings`).
- The user's messages and the anchor list are added around the body by code (`internal/loop/summary.go:AnchorsOf`),
  so those are exact whatever the model writes.
- C12 screened it (`docs/measurements/e1-calibration-c12-2026-11-30.md`): **not shown**, 17 of 36 against 16 of 36,
  and `summarize` stays off. Its mechanism metrics: 155 summaries in arm B's 36 runs (4.31 a run), and 1 of 155
  without the summarizer's body.
- **What nothing measures:** whether a line in one body is still in the next. The headings check passes a body that
  kept its headings and dropped a decision. A session's oldest facts have been through every rewrite since.

**Dreaming (§6.7): designed, not built.** It "proposes changes to `.agents/knowledge/`": fix, merge, add, prune, as a
diff the owner reviews. The design does not say what form the model's output takes, what a claim must point to, or
what a prune needs. One protection is already there and needs no model: a page is pinned to its code's hash, and a
page whose code changed is not loaded as fact until checked.

## 3. Proposed for §6.7: how dreaming writes

Proposed text, to follow "How dreaming runs":

> - **What the dreaming model writes: statements, never pages.**
>   - A statement is one of four verdicts on one line of one page: `add` a line, `change` a line, `correct` a line,
>     or `end` a line. `change` is for code that moved on; `correct` is for a line that was wrong when written.
>   - Each is a constrained tool call (`tool_choice` "any"), so the model cannot reply with anything else, and each
>     asks one thing.
>   - tack's code applies the statements and produces the diff the owner reviews. A line no statement names is
>     carried over byte for byte. The model never sees a page as something to rewrite.
>   - Merging duplicates is one line kept word for word and the other ended, quoting the line that stays.
> - **Every statement names its source, and tack checks it before the diff is proposed.**
>   - A source is an event in a session the job was given (session id and seq), or a file and symbol at a content
>     hash.
>   - The check, in code: the event exists and is in the job's input; the symbol exists at that hash, through ken.
>   - **The model's own prose is not a source for a fact about the code.** A tool result or a user message is. This
>     is the transcript rule, "check the model's claims against what tack saw", applied to memory.
>   - A statement that fails the check is dropped and counted. It is never repaired, and a reviewing call, if one is
>     added, sees only the statement and its declared source.
> - **Ending a line needs evidence, and the default is to keep.**
>   - An `end`, `change` or `correct` carries a quote. Code checks the quote is in the source, word for word. No
>     quote, no change.
>   - A line not being mentioned in recent sessions is never a reason to end it.
>   - A page whose code changed is already held back by its pin. That state is "unchecked", not "ended": dreaming
>     checks such a page against the new code, and does not prune it for being old.
>   - Why the default leans this way: a stale page is caught by its pin or by the owner reading the diff, while a
>     wrongly ended line leaves quietly.
>   - An ended line leaves the page. git keeps the old text, and the job's record keeps the quote that ended it.
> - **What dreaming's first screen counts,** beside whatever it measures about usefulness: statements dropped by the
>   source check, lines ended, and, from the owner's review of the diff, lines ended that still held. The last is its
>   own number, kept apart from stale lines left in.

**Not taken from the reply:** voting across several samples before ending a line (the quote check is cheaper and
exact); separate valid-from and valid-to dates (git and the session log already hold when); sorting facts into
single-valued and multi-valued (facts about code are not that shape).

This costs nothing until dreaming is built. It fixes the form of the job's output while that is still free to choose.

## 4. Proposed for §7.6: measure first, then change how the summary is updated

**M0: count what the rewrites lose, on logs that already exist.** No model call; minutes.
- **Input:** C12's B and C runs, 296 summaries, which the partial record places under
  `~/tack-runs/e1/c12-2026-11-10/s12/` on the Mac. Each `compaction` event logs its summary word for word.
- **Count:** for each session, for each consecutive pair of bodies, the lines of the earlier body that are absent
  from the later one, exactly and then with whitespace and case folded, by heading.
- **Read:** a sample of 30 absent lines by hand, each marked replaced (the later body says the same thing, or says
  it was superseded) or lost.
- **Tool:** a mode of `tools/summarycheck`, which already walks logged sessions.
- **Proposed rule:** if fewer than 3 of the 30 are lost, stop here: the rewrite is not losing much and S1 is not
  built. This gates building an experiment, not adopting a setting, so it takes the lighter process (CLAUDE.md,
  "Rigor matched to stakes"); the owner can ask for a registration instead.

**S1, only if M0 finds loss: the summarizer writes statements, and tack applies them** (`[run] summary_statements`,
off by default). Proposed text, to replace "Updated, not rewritten" under "How the summary is written":

> - **Updated by statements, not rewritten.** For each chunk the summarizer is shown the previous body with its
>   lines numbered, and answers with constrained tool calls: `add` a line under one of the seven headings, or
>   `change` or `end` a numbered line. tack applies them. A line no statement names is carried over byte for byte,
>   so a body cannot lose a decision by leaving it out.
> - **A `change` or `end` quotes the chunk,** and code checks the quote is there. A statement that names a path or
>   symbol found in neither the chunk's anchor list nor the previous body is dropped and counted.
> - **Code writes the headings,** so a reply cannot lack them. The fallback stays for a call that fails.
> - **The body has a line budget per heading,** because a body that is only added to grows, and a summary must be
>   smaller than what it replaces. At the budget tack drops the oldest "Done" lines first; their paths stay in the
>   anchor list. "Goal", "Constraints" and "Decisions" lines are never dropped by the budget.

- **What S1 might also buy:** a shorter reply per chunk than a whole body, which matters where decoding is the slow
  part. That is a guess until M1 counts it.
- **M1, S1's own check:** tier 1, the same logged stretches through both ways of writing, counting lines lost, reply
  tokens and failed calls. No pass-rate screen: `summarize` itself is not shown, so S1 does not earn 108 runs of its
  own. It would ride along if `summarize` is ever screened again.
- **The open design point is the budget.** Rewriting is how today's summarizer compresses. Statements keep lines
  exact and hand compression to a rule, and the rule above is a first guess.

## 5. What this does not change

The pins, the index, loading by the harness, memory off in measured runs (§6.7); the anchor list, the user's messages
kept word for word, the triggers, re-retrieval, the fallback (§7.6). No protocol change, and no new event type: the
`compaction` event already logs the summary it produced, whichever way it was written.

## 6. Order and size

| step | what | size | when |
|---|---|---|---|
| D1 | §3's text into DESIGN §6.7 | docs | on the owner's yes |
| M0 | the count on C12's logs | S, no model, no machine time to speak of | done 2026-12-03; repeated on new logs 2026-12-04 |
| S1 | statements for the summary, behind its setting | M | built behind its setting; M1's rule says drop; kept as an opt-in (owner) |
| M1 | S1 against today's summarizer on logged stretches | S, tier 1 | done 2026-12-04: drop (`docs/measurements/m1-summary-statements-2026-12-04.md`) |
| — | dreaming itself | as §6.7 already orders it | unchanged |

## 7. Decisions for the owner

Answered by Francis, 2026-12-03: the proposed choice on all five.

1. **§3's wording into §6.7 now,** before dreaming is built: yes (proposed), or hold it until dreaming is scheduled.
2. **Run M0:** yes (proposed), or leave the summarizer alone while `summarize` is off.
3. **M0's rule:** stop under 3 lost of 30 (proposed), another threshold, or a registered rule.
4. **An ended line:** leaves the page (proposed), or moves to a "History" section of the page, which costs window
   when the page is loaded.
5. **The model's prose as a source:** never, for a fact about the code (proposed), or allowed when a tool result in
   the same turn backs it.

## 8. Not in scope

A screen of whether memory helps (§6.7 already defers it to a set of related tasks); recall by embeddings or by word
match (auto-context covers it); the post's other two lessons, resampling one recorded request before running a screen
and its warning that a shorter prompt is not always better; which model does the dreaming.
