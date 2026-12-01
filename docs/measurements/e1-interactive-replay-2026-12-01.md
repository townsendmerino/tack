# The interactive sessions replayed through `interactive-v1`, no model (2026-12-01)

<!-- citations-at: fadadb9 -->

**Status: read 2026-12-01. The registration is below, with each change made to the instrument; the result follows it.** It answers item 2 of
`docs/design/proposal-interactive-profile-2026-12.md` §6 (Francis said yes to items 1, 2 and 4 on 2026-12-01). **It
settles nothing about quality:** a replay holds the model's recorded calls fixed, so it shows how much room the profile's
settings would have given the window, not what a model would have done with that room.

## What is replayed

The two logged sessions (`s_01M8QVM5RJTFMWQ6F6GJSF4F0D`, `s_01M8QXJ04V86H4P63CJF7YZYPG` in the Mac's session store).
`tools/replayinteractive` rebuilds each from its `events.jsonl`: the user messages as the turns, the assistant messages as
the scripted model, and the same tool calls run by the real tools on the same checkout of ken. The real loop
(`internal/loop`) runs them, so `lean_results`, `mask_observations`, `summarize`, `fit_window` and the pre-send window
check are the product's code, not a copy.

- **Arms:** A is `bundle-v1` (what the sessions ran). B is `interactive-v1`: A plus `lean_results`, `mask_observations`
  and `summarize`.
- **Windows:** 16,384 and 32,768, each session, each arm: 8 replays.
- **Prompt size:** a request's prompt is estimated as an intercept plus a slope times its wire bytes, a least-squares
  line through arm A's requests at the recorded window against the log's recorded prompts (two passes). **Amended
  2026-12-01, before any run on the real logs:** the first draft said one bytes-per-token rate; the replay's request lacks
  the instruction head the logged requests carried (about 800 tokens), so a rate through the origin would put every
  request low by that much, and the intercept takes it. The scripted server reports that estimate as usage and answers
  `count_tokens` with it.
  **Amended again 2026-12-01, after a first run of the validity check and before any arm B row was read:** the line is
  fitted only on requests whose history matches the log (every earlier tool result has its recorded byte size, in this
  turn and the turns before it), because a row after a result that differs would teach the line the difference. The first
  run fitted every row; its validity lines were: the first session's turn endings reproduced, with a median prompt fit residual
  of 1,360 tokens (largest 5,199) and 7 of 26 tool results differing; the second session's turn endings not reproduced,
  because the replay's token budget (the product's per-turn default, which the log's prefix reuse had kept under) ended
  its turns as `budget`. The token budgets were lifted then (a replay has no reuse to credit); after review the request and tool-call budgets are lifted too, so the replay's longer turns are not ended by them (`MaxWall` and `MaxErrors` keep the product's defaults). The line is fitted as above.
  **And a third time, again before any arm B row was read:** the second run fitted the first session on one request, because
  an intercept guess of 800 tokens put its first request above the log's 845 and the replay then cut results the log had
  whole. The fit now starts from a line through the log's first prompt before it is refined as above.
  **A fourth time, before any arm B row was read:** that run's first session still cut results the log had whole (its
  `fit_window` reads bytes per token from the request and its prompt, and the replay's request lacks the instruction head the
  log's carried, so the rate read low). The replay now pads the first user message with filler, sized so the first
  request's bytes match its recorded prompt at 0.30 tokens a byte (the rate the second session fitted), and the line is
  then fitted on top of that. The padding stands for the head and carries no content; it is in every arm and window.
  **A fifth time, before any arm B row was read:** that padding came out at about 400 bytes, and the first session still cut
  a result the log had whole. The head's size is not in the log, so it is now chosen by search: the padding, in steps of
  250 bytes up to 12,000, at which arm A at the recorded window reproduces the most of the log's tool-result sizes (the
  smallest on a tie). The log's tool results are the only trace of the state `fit_window` was in, and this uses them to
  recover one number the log lacks; the validity lines then report how many results still differ.

**The registered check, on the final instrument (read before any arm B row):** the second session's turn endings are
reproduced. **The first session's are not**: its turn 3 is the one-word message sent to the model (16,339 tokens of 16,384 in
the log, `end_turn`), and the replay's estimate put it over, `window_full`. Under the registration, **no arm B row is read for
the first session.** That is the rule, and it stands as written.

**An amendment made after that read, not registered in advance, so it is labelled wherever it is used:** `-knife-edge 3`
leaves out of the comparison of endings a turn that ended `end_turn` with a recorded prompt within 3% of the window (a turn that ended `window_full` is always compared), because an estimate of
the prompt cannot call such a turn either way (the replay's median prompt fit residual is a few hundred tokens, 2% of 16,384). The
first session's arm B rows are shown under it and marked so; the second session's are as registered.
- **The summarizer** is answered with a summary of 3,270 bytes carrying the seven headings: the median body of C12's 295
  summaries (`e1-calibration-c12-2026-11-30.md`'s runs). Its content is not a real summary.
- **No cache model:** time and re-prefill cost are not replayed, only prompt size.

## Fixed before the run: what is reported

For each of the 8 replays, per turn:
1. the estimated prompt tokens at each request, as a table;
2. how the turn ended (`end_turn`, `window_full`, or another stop) and the request it ended on;
3. the number of requests whose estimated prompt is at least 90% of the window;
4. the compactions: for each, its kind (mask or summary), the request it came before, and the prompt before and after;
5. the tool results `fit_window` replaced with a "not shown" note.

**Validity check, reported first:** arm A at the recorded window (16,384 for the first session, 32,768 for the second)
against the log: the same stop reason for each turn; the estimated prompt at each request against the recorded one
(largest and median residual; in-sample, since the line is fitted to those prompts, so they are residuals and not an accuracy); the tool-result sizes against the recorded ones (how many differ). If A does not reproduce
the log's turn endings, no B row is read, and the record says so.

**Not reported as a finding:** any pass rate, any claim that B's answers would have been as good or better, and any time
figure.

## Result

Both sessions were run by `go run ./tools/replayinteractive -knife-edge 3 -recorded 16384,32768 SESSION SESSION` (the
output is in the reproduction line below). **What the registered rule gives:** the second session's validity holds and its
rows are read as registered. **The first session fails the registered validity check** (its turn 3, the one-word message at
16,339 of 16,384 tokens in the log, ends `window_full` in the replay), so under the registration no arm B row is read for
it. Its rows below are shown under the labelled `-knife-edge 3` amendment and are not registered results.

### Validity of arm A at the recorded window

| | first session (16,384) | second session (32,768) |
|---|---|---|
| turn endings | log: end_turn, window_full, end_turn. Replay: end_turn, window_full, **window_full** (turn 3 only, at the edge) | log: end_turn, window_full. Replay: the same |
| the window_full turn ends at | log request 17; replay request 10 | log request 49; replay request 47 |
| prompt fit residual against the log (in-sample: the map is fitted to these prompts) | 10 paired requests: median 338 tokens, largest 762 | 47 paired: median 158, largest 643 |
| tool-result sizes against the log | 20 paired, 1 differs (an 8,129-byte read the replay cut to 2,570); 6 of the log's results have no replay counterpart because the replay's turn 2 ended sooner | 46 paired, 3 differ (11,273 bytes against 11,189; a 1,826-byte result the replay replaced with a 50-byte note; a 103-byte note the replay wrote as 50) |
| the prompt map | fitted on 3 requests; 250 bytes of padding | fitted on 9 requests; no padding |

So arm A reproduces the log's kinds of ending, not their timing: **the first session's replay reaches the window seven
requests earlier than the log did**, and every figure below carries the fit residuals above, which are in-sample and so flatter the estimate (a few hundred tokens, 2 to 3% of the
window).

### Arm B against arm A, same recorded calls, same window

"Last request" is the request a turn's last response came from. Prompts are the estimates above.

| session, window | arm | turn endings | turn 2: first prompt, peak | requests at 90% of the window or more | compactions | results "not shown" |
|---|---|---|---|---|---|---|
| first (labelled), 16,384 | A | end_turn, window_full (request 10), window_full | 14,014; 16,304 | 6 of 10 | none | 14 |
| | B | end_turn, end_turn, end_turn | 8,788; 14,531 | 0 of 18 | 3 (summary before request 6, mask before 8, summary before 17) | 9 |
| first (labelled), 32,768 | A | end_turn, end_turn, end_turn | 18,764; 32,020 | 14 of 18 | none | 13 |
| | B | end_turn, end_turn, end_turn | 8,788; 25,627 | 0 of 18 | 3 (mask and summary before request 9, summary before 18) | 0 |
| second, 32,768 (recorded) | A | end_turn, window_full (request 47) | 26,554; 32,737 | 22 of 47 | none | 15 |
| | B | end_turn, end_turn | 19,225; 25,511 | 0 of 50 | 4 (mask and summary before request 33, again before 47) | 0 |
| second, 16,384 | A | end_turn, window_full before its first request | turn 2 does not start | 6 of 21 | none | 7 |
| | B | end_turn, end_turn | 10,123; 13,452 | 0 of 50 | 9 (6 summaries, 3 masks) | 1 |

- **Where `window_full` would have come:** arm A, the first session at 16,384: turn 2, request 10 of the replay (request 17
  in the log). The second session at 32,768: turn 2, request 47 (49 in the log). At 16,384 the second session's turn 2
  would not start. Arm A at 32,768 for the first session reaches 32,020 of 32,768 and ends normally, 14 of its 18
  requests at 90% or more. **Arm B ends no turn `window_full` in any of the eight replays and has no request at 90% of the
  window.**
- **What B did to the first request of turn 2:** 8,788 against A's 14,014 (first session, 16k), because `lean_results`
  cuts the three large reads of turn 1 (peak 7,999 against 13,224). The compactions then held the prompt under 14.6k at
  16k and 25.7k at 32k.
- **What it cost, in what the replay can count:** 3 to 9 compactions a session at the sizes above, each a cache break the
  replay does not price (the live cost is one re-prefill of the new, smaller prompt; C12 saw a median wall time of 986 s
  against 191 s on one-turn tasks). The summary the replay inserts is 3,270 bytes of filler with the right headings.
- **The second session's B turn 2 ends at the end of the script,** request 50, because the log's recorded calls run out;
  the real turn would have gone on, and that is not a finding.

### What this does and does not say

- **It says** that, for these two recorded sequences of calls, the profile's settings keep the prompt under 90% of the
  window where the bundle alone ran it to the window, at 16,384 and at 32,768.
- **It does not say** that the model would have answered as well, or at all: the calls are the recorded model's, the
  results are not what a model asked for after a summary, and the summary is filler. It does not price the re-prefill or
  say how long a turn would take. It does not say the profile is better, only that it makes more room. It settles nothing
  about quality.
- **Reproduction:** `go run ./tools/replayinteractive -knife-edge 3 -recorded 16384,32768
  "$HOME/Library/Application Support/tack/sessions/s_01M8QVM5RJTFMWQ6F6GJSF4F0D"
  "$HOME/Library/Application Support/tack/sessions/s_01M8QXJ04V86H4P63CJF7YZYPG"` on the Mac, with the ken checkout the
  sessions ran on (`~/tack-try/ken`, cloned 2026-11-30 19:45). Without `-knife-edge` it prints the registered check and
  ends INCONCLUSIVE for the first session. The full per-request tables are in the tool's output; the two runs are kept on the Mac at
  `~/tack-runs/e1/interactive-replay-2026-12-01/replayinteractive-2026-12-01-strict.md` and `-edge3.md`.
