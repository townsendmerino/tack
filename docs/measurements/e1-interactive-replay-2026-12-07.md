# The interactive replay on driven sessions (2026-12-07)

<!-- citations-at: 2093512 -->

**Status: read 2026-12-07.** On the three sessions whose arm A reproduced the log exactly, `interactive-v1`'s settings never
let the window fill. That was at 16k and at 32k, while `bundle-v1` filled it in two of the three at 32k and in all three at
16k. This answers item 2 of `docs/design/proposal-interactive-profile-2026-12.md` §6 for these sessions: the mechanism fires
and frees the room. **It says nothing about the answers or the time.** The replay holds the model's calls fixed and does
not model the KV cache.

## What ran

- **Sessions:** `tools/drivesessions` with `tools/drivesessions/suite-v1.txt` (4 conversations, 20 prompts), plan mode,
  `bundle-v1`, nobara's Qwen3.6-35B-A3B at a 32,768 window. Run 15:14 to 16:22 PST, driver at `b6b2dd6`, daemon at
  `f029362`. Logs are in `~/tack-runs/drive/state/sessions/`, and the manifest and run log are in
  `~/tack-runs/drive/run-2026-12-07/` on the Mac.
- **Replay:** `tools/replayinteractive` at `2093512`, `-windows 16384,32768 -recorded 32768` for each. Arm A is `bundle-v1`.
  Arm B is `interactive-v1` without `history`, which the replay does not model. Each request byte for byte the log's is
  given the log's recorded prompt, and the others get the map's estimate. `search` and `symbol` run on ken bm25 over the
  same clone.

## Validity (arm A at 32k against the log)

| conversation | session | requests exact | results differ | endings | verdict |
|---|---|---|---|---|---|
| ken-search-path | `s_01M99CMT0K5WHGVBG3EAF8V7Z2` | 39 of 39 | 0 of 37 | same | reproduced |
| goinfer-request-life | `s_01M99DS21KVWJV00XFGA9N3B5R` | 8 of 32 | 1 of 31 | same; turn 2: log 2 requests, replay 0 | **not reproduced: no arm B row read** |
| aikit-bm25 | `s_01M99ET5PD6ZR7SE5AYTMGTYWT` | 21 of 21 | 0 of 23 | same | reproduced |
| tack-compaction | `s_01M99FFANDW2CF6QW8G8Y9F14D` | 24 of 24 | 0 of 20 | same | reproduced |

**Why goinfer-request-life fails:** its request 8 called `symbol` while ken's symbol index was still building, and the live
result was that error (82 bytes). In the replay the index is ready and the call returns another answer (84 bytes). From
there the history differs. The result depended on timing, which the replay cannot reproduce. Feeding the log's own result
back for a ken call that returned that error would fix it. That is left for a later change.

## Result (the three reproduced sessions)

The ending of each prompt. **W** is `window_full` (a turn with 0 requests was refused before sending). **ok** is `end_turn`.
**ran out** is a turn that reached the model with room but whose log had no recorded reply to play: the replay cannot
say what the answer would have been, only that the request was sent. Turn 1 of goinfer is not shown.

| conversation, window | arm A (`bundle-v1`) | arm B (`interactive-v1`) | requests ≥ 90% of window, A / B | B's compactions |
|---|---|---|---|---|
| ken, 32k | ok, W, W, W, W | ok, ok, ran out ×3 | 26 of 39 / 0 of 42 | 2 summaries, 2 masks |
| ken, 16k | ok, W, W, W, W | ok, ok, ran out ×3 | 7 of 18 / 1 of 42 | 5 summaries, 3 masks |
| aikit, 32k | ok ×4 | ok ×4 | 0 / 0 | none |
| aikit, 16k | ok, ok, ok, W | ok ×4 | 4 of 18 / 0 of 21 | 2 summaries |
| tack, 32k | ok, ok, ok, W, W, W | ok ×4, ran out ×2 | 13 of 24 / 0 of 26 | 1 summary |
| tack, 16k | ok, ok, W, W, W, W | ok ×4, ran out ×2 | 9 of 17 / 0 of 26 | 4 summaries |

"Not shown" notes, results `fit_window` replaced: ken 15 / 0 and tack 8 / 1 at 32k; ken 8 / 2, aikit 6 / 1 and tack 11 / 2
at 16k.

## What it does not show

- **Answers:** whether a summary or a masked result leaves the model answering as well, or whether it would have read
  something else.
- **Time:** every summary is an extra model call, and a compaction changes the prompt's prefix, so the next request
  prefills from cold. C12 measured `summarize` at a median 986 s a run against 191 s without
  (`e1-calibration-c12-2026-11-30.md`). At 16k, ken's arm B summarized five times.
- **`history`:** it is in `interactive-v1` but not replayed.

A live run of the same suite under `interactive-v1`, using the driver, would show the time and whether the answers hold.
The driver refuses `history` today (`tools/drivesessions`, `checkConfig`), so that run needs it allowed for a run whose
logs are not for this replay.
