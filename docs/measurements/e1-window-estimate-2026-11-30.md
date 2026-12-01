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
