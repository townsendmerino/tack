# E1: tack's window accounting against the server's measured prompts (2026-11-30)

<!-- citations-at: b995afe -->

**Finding: `fit_window` declares the window nearly full with a median of 1,720 tokens still free (p90 2,423), about a
tenth of the 16k window.** It holds back `max_tokens` plus 512, 2,560 tokens, for the next reply, where the 35B's replies
have a median of 34 tokens and a p99 of 304. It also converts the room to bytes at 85% of the measured rate. How the
free window divides between the two is not measured here. The pre-send estimate overcounts too (median +161
tokens, p90 +948). That costs a `count_tokens` call, not window, except where something takes the estimate as the room.
The handoff's findings request did exactly that in C15's tier 1 (`e1-handoff-tier1-2026-11-30.md`). No setting is changed
here. This is a no-model check, asked for in #241's review.

## What was read

- **Runs:** the 35B at 16,384, the C8 to C10 records' runs (the 396 gate 0 read) and C15's three tier-1 runs. 371 runs
  were read, with 8,009 request pairs and 8,380 replies.
  - **Skipped:** 28 runs, all of C9's s153 B arm (`best_of = 3`). Each attempt there is its own session, so its request
    dumps cover attempts its events do not.
- **The tool:** `go run ./tools/replayestimate <results.jsonl...>`. The output is
  `~/tack-runs/e1/window-estimate-2026-11-30/replayestimate.txt`.
  - **Pairs:** each conversation request's JSON as sent (the pilot's `requests/NNNN.req.json`) with the prompt the server
    reported (`usage`).
  - **Pairing:** a run is read only when its conversation dumps and its requests match in number, the requests are
    numbered 1, 2, 3 … in order, and every pair's bytes per measured token lies between 1 and 8. Every run outside C9's
    `best_of` arm passed. No result record or event line failed to decode.
  - **Bytes:** goinfer's wire JSON, not tack's own marshalling of the request (`loop`'s `reqBytes`). The estimate's error
    comes from the bytes added between requests, where the two agree closely.

## The read

| quantity | n | p10 | p50 | p90 | p99 | sign |
|---|---|---|---|---|---|---|
| pre-send estimate − measured prompt: added bytes at 2.0 bytes a token (`overWindow`; the handoff's room) | 8,009 | +110 | **+161** | **+948** | +2,434 | over in 100% |
| the same at the last request's own bytes-a-token rate | 8,009 | −187 | +30 | +52 | +85 | over in 69% |

Both estimate rows count bytes added from zero up: after a compaction shrinks the request, each estimates the last
prompt, as `overWindow` does. That gives both the same maximum (13,048), at a compaction.
| reply output tokens | 8,380 | 23 | **34** | 53 | 304 | — |
| `fit_window`'s reply reserve left unused (`max_tokens` 2,048 + 512 − output) | 8,380 | 2,507 | **2,526** | 2,537 | 2,540 | — |
| window free at the request after a "window nearly full" note | 2,562 | 537 | **1,720** | 2,423 | 2,868 | — |

## What it says

- **The note fires with a median of 1,720 tokens free.** `fitRoom` gives a response's tool results whatever
  the window holds after the prompt, the reply, and then the next reply's `max_tokens` plus 512, at 85% of the
  measured bytes-a-token rate. With `max_tokens` at 2,048 that holds back 2,560 tokens a request. The 35B's replies (forced
  tool calls, thinking off) use a median of 34. Results are cut, then replaced by the nearly-full note, with a median of
  1,720 tokens still free at the next request. That is the state the failing runs repeat in (C10's mechanism table), and the state
  R3 fired in. Two parts of `fitRoom` hold back room, the reply reserve and the 85% rate factor. How the free window
  divides between them is not measured here; the counterfactual below varies the reserve alone.
- **The pre-send estimate is safe where it is used.** `overWindow` only decides whether to ask `count_tokens`, and the
  count decides. Its overcount costs a count. The handoff's room check took the same estimate as the room, which cost
  task 1 its findings: 288 tokens over, so 196 allowed where 484 were free.
- **The last request's own rate estimates well:** median +30 tokens, p90 +52. It can undercount, at p10 −187, so it is
  not a hard cap on its own. It is a better room estimate than 2.0 bytes a token wherever an undercount is caught later.

## Proposal (not built; a direction for the owner)

1. **Reserve the reply's likely size, not `max_tokens`, in `fit_window`.** For example, 512 tokens plus the margin, or
   the session's own p99 reply. Then set each request's `max_tokens` to what is left, so a long reply is cut by the
   server, not refused, and an edit too long for the window fails visibly. **A projection, not a replay:** a reserve of
   1,024 instead of 2,560 frees 1,536 tokens of room a request, which would put the nearly-full note up to that much
   later. How each run would then have gone is not replayed. `fit_window` is in the adopted bundle, so this changes what
   ships, and it needs its own screen: a registration, then interleaved arms. That is the owner's decision.
2. **Any new code that takes an estimate as room uses a count or the own-rate estimate,** not 2.0 bytes a token. Only the
   handoff, now stopped and unmerged, did.

## A counterfactual for the reserve (fixed 2026-11-30, before the replay was run)

**The question.** If `fit_window` reserved less than `max_tokens` plus 512 for the next reply, how much later would the
nearly-full note fire, and how many requests would overrun the window? Asked for by the coordinator, so the owner can
judge whether a screen is worth a night.

**The arms.** The reply allowance A replaces `max_tokens` (2,048) in `fitRoom`. The 512-token margin, the 85% rate
factor and `fitMinBytes` stay as they are. The values were fixed here, before the replay ran:
- **A = 2,048:** today's rule. This arm is the validation: it must reproduce the logged notes.
- **A = 1,024.**
- **A = 512.**
- **A = 304:** the p99 of the replies measured above.

**The method: a static, one-step replay on the logged trajectories, with no model.**
- For each logged response, compute `fitRoom` with A from the response's usage and the request's bytes, and re-run
  `fit` over that response's results in order. Each result's original size is recovered from what was logged: its
  length when whole, Y from a cut's "cut X of Y bytes", and N from the note's "(N bytes".
- **Notes:** the notes per arm; the runs with any note; and, per run, the prompt at its first note against A = 2,048's.
  The model is not re-run. A run's later requests are the logged ones, and a reply that would have differed is not
  modelled.
- **Overruns:** for each response that `fit_window` limited (a cut or a note), the replay lets the results take A's
  larger room. It converts the extra bytes to tokens at that response's own measured rate: the prompt's growth to the
  next request over the bytes shown. A request overruns when that next prompt, plus the next logged reply, passes
  16,384.
- **Reported, decided nothing:** the arms side by side. This is ordinary engineering, and it settles nothing alone. A
  screen of a changed reserve would need its own registration.

### The counterfactual's read (2026-11-30 18:35)

`go run ./tools/replayestimate -reserve 2048,1024,512,304 <the same results files>`. The output is
`~/tack-runs/e1/window-estimate-2026-11-30/replayestimate-reserve.txt`. It covers the same 371 runs.

**Validation (corrected 2026-11-30 19:25, from #244's review).** A = 2,048 reproduces the log:
- For all 8,331 responses with results, the replay's note count matches the logged one.
- For all 2,899 responses `fit_window` limited, both the cuts and the notes match the log.
- The bytes the replay shows on those differ from the log by a median of +14 (p90 +14, at most +21). That is the replay's
  estimate of a cut marker's length.
- **The overrun check, corrected 2026-11-30 19:53 (#244's review of 83a662a).** The first reading had two faults.
  - **It measured the extra bytes against the log's,** so the replay's own error showed up as overruns: 23 at today's
    rule, none of which shows in the logged numbers alone. The first reading called them "the logged trajectories'
    own", which was wrong.
  - **Its rate was unguarded:** the prompt's growth over the bytes shown. After a compaction that rate is negative, and a
    real overrun is missed. After a note-only response it is inflated, because the note is tiny while the prompt grows
    by the reply and the wrapping, so overruns are invented.

  **The corrected check:**
  - It measures each arm's extra bytes against the replay's own A = 2,048, so today's rule adds none by construction.
  - It converts them at the response's measured tokens a byte, held to at most 1/2.0 (the most tack assumes).
  - It takes that cap as the rate when the prompt did not grow or the response showed under 1 KiB.

  In 29 limited responses the next request has no measured prompt: refused as too long, or the run ended there. They are
  the same 29 in every arm and are not counted as either.

| A (reply allowance) | notes | runs with a note | prompt at a run's first note, p10 / p50 / p90 | overruns of 2,753 limited responses: lower bound, upper bound | first reading (wrong) |
|---|---|---|---|---|---|
| 2,048 (today) | 2,708 | 251 | 13,560 / 13,878 / 14,231 | 0, 0 (by construction) | 23 (0.84%) |
| 1,024 | 1,576 | 222 | 14,463 / 14,523 / 15,190 | **3 (0.11%), 310 (11.3%)** | 31 (1.13%) |
| 512 | 873 | 162 | 14,973 / 15,045 / 15,641 | **6 (0.22%), 1,072 (38.9%)** | 288 (10.5%) |
| 304 | 675 | 133 | 15,192 / 15,259 / 15,834 | **43 (1.56%), 1,323 (48.1%)** | 468 (17.0%) |

**The bounds** (20:15, from #244's review of 42646dd). The corrected check costs each extra byte at the response's
measured tokens a byte, capped at 1/2.0. The pairing guard admits rates up to one token a byte, so that figure is a
**lower bound**, not an upper one as 19:53's reading said. The upper bound lifts the cap to one token a byte, and costs
at one token a byte where the rate is not measured (after a compaction, or a note-only response, which is most limited
responses). That makes it loose. The true one-step count lies between the two, and this replay cannot place it closer.
The outputs are `replayestimate-reserve-v3.txt` (the lower bound) and `-v4.txt` (both).

**The shift, paired run by run** (corrected 19:25). The first reading compared two medians over different sets of runs:
251 runs have a note at 2,048, and 222 at 1,024. Read per run instead. Over the runs with a note in both arms, the
first-note prompt at A minus at 2,048:

| A | runs with a note in both | p10 | p50 | p90 | runs whose note goes away |
|---|---|---|---|---|---|
| 1,024 | 222 | +299 | **+671** | +1,151 | 29 |
| 512 | 162 | +836 | +1,185 | +1,734 | 89 |
| 304 | 133 | +976 | +1,396 | +1,836 | 118 |

The output with these lines is `replayestimate-reserve-v2.txt`, beside the first.

**What it says, within what a static replay can say:**
- **A = 1,024 moves a run's first note a median of 671 tokens later, run by run** (p10 299, p90 1,151). In 29 more runs
  there is no note at all. It gives 42% fewer notes. Its overruns lie between 3 and 310 of 2,753 limited responses
  (0.11% to 11.3%), against today's 0. The first reading's "8 over a floor of 23, about 0.3 points" was the replay's
  error.
- **Lower allowances: the replay cannot say how much they overrun.** At A = 512 the bounds are 0.22% to 38.9%, and at
  304 they are 1.56% to 48.1%. The first reading's 10.5% and 17% lie inside them and came from its inflated rate.
- **The shift is smaller than the allowance given back** (a median of 671 tokens for 1,024). Why is not measured here.
- **What this cannot say:** whether more passes follow. The model is not re-run, so a run's later requests are the logged
  ones, and a run that would have edited sooner is not modelled. That is a screen's question. C16 screens A = 1,024 as
  registered. A = 512 is not shown unsafe by this replay, and not shown safe either. C16's safety counts, the server's own
  refusals, are what can say how an allowance overruns: a later arm is the owner's call.

**For C16 (§22 of the pre-registration).** Its predictions were written from this record's first reading, the 650-token
shift between two medians. They stand as committed: C16's verdict is on passes, and its prediction of a first note
300 to 1,000 tokens later holds the paired median of 671.

The overrun figures were corrected at 19:53 (above), after §22 was committed. §22's opening paragraph quotes the first
reading: "about 0.3 points more overruns" and "lower allowances overrun 10% to 17% of limited responses". The
corrected bounds are 0.11% to 11.3% at 1,024, 0.22% to 38.9% at 512, and 1.56% to 48.1% at 304. §22 stays as committed. Its safety prediction (B's
prompt-too-long refusals over A's by 0 to 3) and its stop rule were set on the server's refusals, not on this replay,
and stand as they are.
