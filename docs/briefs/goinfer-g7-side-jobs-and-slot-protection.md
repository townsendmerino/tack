# Brief for goinfer: protect open turns from side jobs and subagents (tack's G7)

<!-- citations-at: tack 785b0a7, oxil c400a7c -->

**From:** tack (DESIGN §8.3, §13 G7; 2026-12-22). **For:** goinfer's usual process: task doc or brief, then its own
session, then goinfer's gates. Nothing here changes tack until goinfer settles the contract.

## What tack needs

**A side job must never evict an open turn's KV cache** (DESIGN §8.3). On an 8 GB GPU (nobara's RTX 2070 SUPER) or a
16 GB Mac running a 16k window, VRAM leaves little room beside one active conversation. A side job on the same model
(the `-fast` alias shares weights and KV slots) carries a different prefix; if it takes the active turn's slot, the
turn re-prefills its whole prompt on the next step.

Today tack already runs three distinct request classes against the same model server:

1. **Main session turns** (`internal/loop/loop.go:Session.Run`): append-only over `/v1/messages`, carrying
   `X-Request-Id: <session>.<n>` (`internal/loop/loop.go:formatRequestID`).
2. **Side jobs** (`DESIGN.md` §8.3):
   - `internal/loop/summarize.go:SummarizeInContext` (in `interactive-v1`) appends a summary ask to the active
     conversation on `-fast`, so it extends the main prefix directly.
   - `internal/loop/summarize.go:Summarize` (chunked fallback when in-context does not fit or fails) sends ~4,000-token
     chunks (`summaryChunkTokens = 4000`) under a separate `summarySystem` prompt (`Request: 0`).
   - Planned §8.3 side jobs: permission-prompt explanations, session titles (today mechanical in
     `internal/core/title.go:titleOf`), commit-message drafts, and fallback log shrinking.
3. **Subagents** (`internal/core/subagent.go:Core.subagent`): child sessions in `ModePlan` (read-only tools, no
   `CLAUDE.md`, no `task` tool) run *inside* a parent turn's `task` tool call while the parent's KV sits idle waiting
   for the child's answer. Because the child's tool list differs from an edit-mode parent's, it shares no deep prefix
   with the parent.

## Prior art read (OXIL)

Audit of OXIL (`zach0028/oxil` at `c400a7c`, Apache-2.0): `oxil-engine/src/hot_pool.rs:decide_pool_match`,
`oxil-models/src/mistral5/hot_pool_route.rs:decide_m5_route`, and `oxil-models/src/univ/hot_pool.rs:decide_univ_route`
route incoming requests across `HotLive`, `HotEscRewind`, `HotFork`, and `ParkedSide` **purely by tokenized prompt
prefix LCP and length heuristics** (no HTTP headers or session IDs):

- When an active hot slot has `>= 2,048` tokens and a non-matching request has `<= 2,048` tokens, OXIL routes it to an
  isolated `parked_side_slot` (reset per call, never inserted into the hot LRU), leaving the main session's KV intact.
- **What transfers:** the non-evicting ephemeral slot (`ParkedSide`) concept — a side job never enters the session LRU
  and never evicts a protected turn.
- **What does not transfer:** inferring ephemerality from prompt length. tack's chunked `loop.Summarize` sends ~4,000-
  token chunks (which exceed `2,048` and would evict the active turn under a length rule), while turn 1 of a fresh main
  session can be under `2,048` tokens. tack already knows at call site whether a request is a main turn, a subagent, or
  an ephemeral side job.

## The ask

First verify what goinfer's current KV/slot manager already guarantees (DESIGN §13 G7). Where it does not already
prevent a side job from evicting an open turn:

1. **Explicit caller intent for ephemeral side jobs (preferred over length heuristics):** an optional HTTP header (or
   admin-socket control) that marks a request as non-evicting / ephemeral — never inserted into `sessionLRU` and never
   allowed to evict an active turn's blocks. When a bounded scratch slot or free headroom exists, goinfer runs the side
   job there; when none is free, goinfer fails fast with a retryable busy/overloaded status (`503` / `529`) so tack
   skips or defers the side job without touching the open turn's cache (DESIGN §8.3). No marker bytes in the prompt
   body (append-only prefix rule).
2. **Or open-turn KV pinning:** if goinfer prefers explicit pinning (by session/slot over the admin socket or header)
   over a non-evicting request hint, state the lifecycle on client disconnect/cancel so a crashed harness never leaks a
   pin.
3. **Subagent interaction on 1-slot hardware:** explicitly specify what happens when a non-ephemeral subagent arrives
   while its parent turn is paused inside a `task` call on an 8 GB / 1-slot GPU. Hard-pinning the parent would deadlock
   or refuse the child unless a second slot fits or the paused parent can spill to the disk tier (G4 / KV7).

## Not asked

- Prompt-length heuristics to guess whether a request is a side job.
- Any change to prefix-matching LRU routing for ordinary multi-turn sessions.
- Any per-session or routing bytes inside the prompt text.

## How tack will check it

- A goinfer test: send turn 1 of session A (~4k+ tokens), then an interleaved ephemeral side job (both `< 2k` tokens
  and `~4k` tokens, distinct system prompt), then turn 2 of session A. Turn 2's `cache_read_input_tokens` stays intact
  — or, when VRAM allows only one slot, the ephemeral side job returns busy/overloaded and turn 2 still hits the cache.
- On tack's side, wire the header/hint on `loop.Summarize` (and future §8.3 side jobs, setting `Request.RequestID` on
  summary requests too) and lock the wire header with a Tier-0 test against `httptest.Server`.
