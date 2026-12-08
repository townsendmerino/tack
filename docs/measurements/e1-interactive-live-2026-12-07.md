# `interactive-v1` live on the driven suite (2026-12-07)

<!-- citations-at: 158ffe6 -->

**Status: read 2026-12-07. Not registered: an observation that informs the owner's choice; it moves no default.** The
same four scripted conversations that `bundle-v1` ran earlier the same day were run live under `interactive-v1`. **15 of
the 20 prompts got a finished answer, against 8 under `bundle-v1`**, and no turn ended `window_full`. All five that did not
finish are in the goinfer conversation: one answer was cut at `max_tokens`, the next turn ran past the driver's 20-minute
cap, and the driver then skipped the last three prompts. The cost is time: the run took 2 h 15 min against 68 min. A
spot-check of the ken answers against the code finds them grounded where the model read the code, with confident invented
detail where it did not.

## What ran

- **Driver:** `tools/drivesessions` at `83f5d5a` with `-history -turn 20m` and `tools/drivesessions/suite-v1.txt`
  (ken `0a7eebf`, goinfer `f655bb8`, aikit `6ade240`, tack `2e78a5f`), plan mode, permission requests denied.
- **Daemon:** the installed `~/.local/bin/tack`, the same binary as the `bundle-v1` run
  (`docs/measurements/e1-interactive-replay-2026-12-07.md`), with `profile = "interactive-v1"`. That profile's settings, from
  the manifest: `edit_tolerances`, `fit_window`, `history`, `instructions_head`, `lean_results`, `mask_observations`,
  `refuse_duplicate_edits`, `result_notes`, `stop_repeats`, `summarize`, `verify_done`.
- **Model:** nobara's Qwen3.6-35B-A3B q4_k_m at a 32,768 window. The summarizer used the same server's `-fast` variant.
- **When:** 16:33 to 18:48 PST. Logs are in `~/tack-runs/drive/state-iv1/sessions/`, and the manifest and run log are in
  `~/tack-runs/drive/run-2026-12-07-iv1/` on the Mac.
- **One run of each arm, not interleaved**, so the times are indicative only.

## Endings and times

| conversation | turn | `bundle-v1` | `interactive-v1` |
|---|---|---|---|
| ken-search-path | 1 | end_turn 5m55s | end_turn 5m20s |
| | 2 | window_full 8m45s | end_turn 5m14s |
| | 3 | window_full 2m59s | end_turn 16m00s |
| | 4 | window_full 0s | end_turn 8m42s |
| | 5 | window_full 0s | end_turn 1m07s |
| goinfer-request-life | 1 | max_tokens 9m58s | max_tokens 14m00s |
| | 2 | window_full 8m02s | cancelled at the 20m cap |
| | 3–5 | window_full 0s | not sent |
| aikit-bm25 | 1 | end_turn 1m11s | end_turn 19m18s |
| | 2 | end_turn 2m39s | end_turn 11m50s |
| | 3 | end_turn 2m59s | end_turn 2m33s |
| | 4 | end_turn 4m04s | end_turn 8m03s |
| tack-compaction | 1 | end_turn 2m51s | end_turn 1m10s |
| | 2 | end_turn 4m40s | end_turn 3m01s |
| | 3 | end_turn 6m03s | end_turn 3m27s |
| | 4 | window_full 3m59s | end_turn 1m48s |
| | 5 | window_full 0s | end_turn 7m16s |
| | 6 | window_full 0s | end_turn 2m55s |

- **Answered (end_turn):** `bundle-v1` 8 of 20, `interactive-v1` 15 of 20.
- **Time per answered prompt under `interactive-v1`:** median 5m14s, range 1m07s to 19m18s.
- **Compactions:** 11 in all: ken 2 summary and 1 masking, goinfer 3 summary, aikit 3 summary and 1 masking, tack
  1 summary.
- **`history` calls:** none, in any conversation. Nothing here shows whether the model would reach for what was summarized
  away when it needs it.

## Where the time goes

- A compaction changes the prompt's prefix, so the next request is prefilled cold. On nobara that is minutes at 25k
  tokens: ken's turn 3 sat at one request for about three minutes after its summary.
- A summary is its own request. The one opening ken's turn 4 prefilled 7,041 tokens with no reuse and wrote 1,676, in
  111 s.
- Among goinfer's last requests, ones that wrote 23 to 98 tokens each took 19 to 43 s, which is prefill, not decoding.
- Long answers are slow to write: a goinfer reply of 1,809 tokens took 106 s.

Faster prefill would help this profile most, since it pays a cold prefill after every compaction.

## Spot-check of the ken answers

Each answer's names, files and line numbers were checked against ken at `0a7eebf`.

| turn | verdict | notes |
|---|---|---|
| 1. Search from entry point to ranked results | good | Every function named exists; most line numbers are exact (`Index.searchCore` at `internal/search/index.go:1265`, `Workspace.SearchWith` at `engine/search.go:277`, `Workspace.toHits` at `engine/search.go:166`). |
| 2. Where BM25 is scored and how it is combined | mixed | The shape is right: weighted RRF with k = 60 (`fuse.RRFWeighted`, `fuse.DefaultK`), and `--rerank-beta` exists. It names the wrong BM25 package (it is aikit's `bm25`), shows code for a `rrfFused` function that does not exist, and says the saturation and boosts apply only when reranking; `hybridRankFused` applies them in plain hybrid mode too. |
| 3. What happens when the index is stale | good | The functions are real (`WatchedIndex.loop`, `WatchDebounce`, `WatchedIndex.enqueueFullResync`, `WatchedIndex.flush`, `WatchedIndex.reconcileCorpusLocked`, `NewWatchedIndexReconciled`); some line numbers are off by a few. It describes the cold-start drift check wrongly: it is the snapshot's per-file mtime and size (`search.FileStamp`). |
| 4. Plan: prefer recently changed files | reasonable, one real miss | A sensible design (record mtimes, carry them to ranking, a decaying boost, off by default), but it says the snapshot holds no mtimes, when `search.FileStamp.MTimeNano` already does. |
| 5. Which tests the plan needs | plausible, partly invented | The test files exist; the test functions it says must change (`TestSearchArgsParsing`, `TestSearchSubcommand`, `TestHybridRRF`) do not. |

Turns 4 and 5 build on the earlier turns correctly after a summary compaction, so carrying the conversation across the
summary worked here. goinfer's cut-off turn 1 answer was specific and grounded (the request path through
`handleMessages`, `streamMessages` and `streamTokens`). aikit's and tack's answers were not checked.

## What it means

- **For `docs/design/proposal-interactive-profile-2026-12.md` §6:** this supports the owner's view that `interactive-v1`
  is the profile for interactive use. It is not the registered screen §6 item 3 describes, so it decides no default.
- **The remaining problem is time, not the window.** It bears on the model choice (`tack eval models`): weight prefill
  speed, and use this run's answers as the quality baseline a faster model must match.
- **`max_tokens`:** one answer of 20 hit the 2,048 default. Raising it reserves more of the window for every reply
  (`internal/loop/fit.go`), unless `fit_reply_tokens` keeps the reserve where it is. That is a separate change for the
  owner.
- **The answers' weak spot is invented detail stated as fact** where the model did not read the code. That is a property
  of the model, to look at in the model survey, not of the profile.
