# The interactive sessions replayed through `interactive-v1`, no model (2026-12-01)

<!-- citations-at: fadadb9 -->

**Status: read 2026-12-01; the replay did not pass its own validity check and gives no answer (see Result).** The registration is below, with each change made to the instrument. It was meant to answer item 2 of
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
(largest and median residual against the recorded prompts, in-sample only for the rows the line was fitted on); the tool-result sizes against the recorded ones (how many differ). If A does not reproduce
the log's turn endings, no B row is read, and the record says so.

**Not reported as a finding:** any pass rate, any claim that B's answers would have been as good or better, and any time
figure.

## The registered check, as first read, and the amendment that followed

**As first read (superseded; see Result):** before the review round the second session's turn endings were reproduced and
the first session's were not (its turn 3, the one-word message at 16,339 of 16,384 tokens, ended `window_full` in the
replay). **That was read with a defect and no longer stands: after the fix, both sessions fail the registered check on turn
2** (the log ended it `window_full`; the replay ends it `end_turn`), and no arm B row is read for either.

**An amendment made after that first read, not registered in advance, and not justified:** `-knife-edge 3` leaves out of the
comparison of endings a turn that ended `end_turn` with a recorded prompt within 3% of the window (a turn that ended
`window_full` is always compared). Its premise was that an estimate of the prompt cannot call such a turn either way, because
the replay's median prompt fit residual was a few hundred tokens, 2% of 16,384. **After the fix that premise does not hold:**
the medians are 668 and 1,110 tokens (4% of 16,384 and 3% of 32,768), mostly out-of-sample (below), so the flag excuses less
than it claims to. It stays in the tool so the earlier run can be reproduced, and **no result is read under it.**

**About the instrument's padding and map, stated plainly:**
- **The first session's map is the one-point fallback** (slope 0.25, intercept through its first prompt), because the fit had
  one matching request and a line needs two distinct points (`fitOLS`). It is not a fitted line.
- **The padding (250 bytes for the first session) was chosen under the 0.30 tokens-a-byte seed and not rechecked** against the
  final map, whose slope is 0.25 for the first session and 0.2673 for the second.
- **The padding search optimizes the same count the validity check reports** (the log's tool-result sizes the replay
  reproduces), so the validity check's result-size line is flattered by it.
- **The residuals are mostly out-of-sample:** the map is fitted on 1 of the first session's 18 paired requests and 5 of the
  second's 49, so only those are in-sample; the rest are residuals against prompts the map never saw.

## Result

**The replay did not pass its own validity check, so no arm B row is read: the answer to "would the profile have helped in
these two sessions" is not given by this instrument.** An earlier version of this record said it was (arm B kept every
request under 90% of the window in eight replays). **That reading is withdrawn:** it rested on a defect in the tool, below.

Produced on mbp2 (Linux, amd64, Go 1.27.4), not on the Mac: the Mac's timing lock was held by a timed run for the morning.
The two session logs and the ken checkout (`b1b22a5`, with macOS's `._*` files removed) were copied there, and the tool
was run from this branch's head. The tool is deterministic: the previous commit's tool, run on mbp2, gave the same prompt
maps, residuals and turn endings as the Mac run of the day before (`replayinteractive-previous-code-edge3.md` against the
numbers in the withdrawn reading), so the platform changed nothing and the change below is the fix's.

### What changed after review, and why the reading is withdrawn

1. **The defect.** `historyMatches` never carried a difference in an earlier turn into the later turns, so rows after a
   result that differs from the log were still used to fit the prompt map. Fixed (`TestHistoryMatchesCarriesADifferenceIntoLaterTurns`
   fails without it). **Numbers changed, and the check now fails:** the first session's map is fitted on 1 request (was 3) and
   the second's on 5 (was 9); the second session's map moves from slope 0.2997 to 0.2673; and **arm A at the recorded window
   no longer reproduces either log's turn endings** (table below). The second session had passed before only because rows
   that should have been left out fixed its map.
2. **The cut-reply rewrite** (a recorded `max_tokens` reply the log's server had cut at the window is given as `end_turn`
   where the replay has room) was added after arm B rows had been read, and it also fired on a genuine 2,048-token cap. It is
   now limited to replies with fewer output tokens than the cap. `-cut-replies-as-recorded` gives the earlier behavior.
3. **Arm B is skipped, and said so,** for a session whose arm A does not reproduce the log; the verdict with `-knife-edge`
   is INCONCLUSIVE and names the amendment, never PASS.
4. The arms are read from a copy of the two profiles in `config.Profiles`, tied to it by a test (which caught a drift while this round was in review: `interactive-v1` gained `history` on main, a tool and stub text the replay does not model, so arm B here is `interactive-v1` without it); the prompt figures are fit residuals, mostly out-of-sample; the count and
   token budgets are lifted (the wall limit and the error budget keep the product's defaults).

### Arm A at the recorded window against the log (registered check), both ways

| | first session (16,384), log: end_turn, window_full, end_turn | second session (32,768), log: end_turn, window_full |
|---|---|---|
| fitted on | 1 request, map 178 + 0.25 bytes | 5 requests, map 162 + 0.2673 bytes |
| **rewrite on** (default): turn endings | end_turn, end_turn, end_turn: **fails** | end_turn, end_turn: **fails** |
| **rewrite off** (`-cut-replies-as-recorded`): turn endings | end_turn, window_full, end_turn: **reproduced, all three turns, under the registered rule** (no `-knife-edge` needed: `replayinteractive-strict-as-recorded.md`) | end_turn, end_turn: **fails** (turn 2: log `window_full`, replay `end_turn`) |
| prompt fit residual (1 of 18 and 5 of 49 rows in-sample, the rest out-of-sample) | 18 paired: median 668, largest 3,327 | 49 paired: median 1,110, largest 3,468 |
| tool-result sizes against the log | 26 paired, 5 differ | 48 paired, 7 differ |

- **Under the registered rule both sessions fail** with the rewrite on, and the second fails with it off. The first session
  passes arm A's check with the rewrite off, so the command prints its arm B rows; but those rows end turn 2 the way the
  script does (`window_full` on the log's last cut reply), which is the artifact the rewrite was added for, so they are not a
  reading. With the rewrite on, which removes that artifact, the first session fails the check. The overall verdict is
  INCONCLUSIVE in every mode, and with `-knife-edge` it names the amendment.
- **Under `-cut-replies-as-recorded`, arm A's `window_full` on the first session's turn 2 comes from the scripted
  `max_tokens` stop** (the log's last reply there ended `max_tokens`, and the loop reads such a stop below the cap as
  `window_full`), not from the replayed prompt reaching the window. It is therefore not evidence that the window was modeled, and
  the first session's "reproduced" row above says only that the script's stop is reproduced. The tool now prints a
  "WITHDRAWN: NOT A READING" banner at the top of every output made in that mode.
- The differing results are mostly the log's "not shown" notes (103 bytes) against full results in the replay: the replay's
  prompt estimate runs low, `fit_window` leaves room, and the replay's history drifts from the log's. A fit on so few
  matching requests cannot fix that.

### The withdrawn reading, for the record

With the defect, the replay's arm B ended no turn `window_full` and kept every request under 90% of the window in all eight
replays (both sessions, both windows), against arm A ending the first session's turn 2 at 16,384 and the second's at 32,768
`window_full`. Those figures came from a prompt map fitted on rows it should not have used. **They are withdrawn and no other
page should quote them.** What remains is the logs themselves: at 16,384 the first session's turn 2 started at 14,206 and ended
`window_full`; at 32,768 the second session's turn 2 started at 26,304 and ended `window_full` (the proposal's section 1).

### What would make the replay answerable

The instrument fails because the log does not hold what the replay needs to price a request: its wire bytes and the instruction
head. Two changes would fix that, and neither is made here:
- the daemon records each request's wire byte count in `request.sent` (a few bytes an event), so the prompt map is fitted on
  every request instead of the few whose history happens to match;
- a replay of sessions recorded after that change, with the same validity check.

Until then, the question is open, and the proposal's step 3 (a measured multi-turn screen) is the only way to answer it.
It settles nothing about quality in any case.

### Reproduction

On mbp2: `~/goinfer-work/replay-run/replayinteractive [-knife-edge 3] [-cut-replies-as-recorded] -root ~/goinfer-work/replay-run/ken
-recorded 16384,32768 SESSION1 SESSION2`, with the two logs under `~/goinfer-work/replay-run/sessions/` and the tool built from
`tools/replayinteractive` at this head. The outputs are kept beside this record in
`e1-interactive-replay-2026-12-01/`: `replayinteractive-strict.md`, `-edge3.md`, `-edge3-as-recorded.md` and
`-strict-as-recorded.md`, **all regenerated at commit `e362a35`**, the branch's last code commit (it adds the tool allowlist and the banner, and lists `history` as not
applicable); the numbers are those of the set made at `a0d4bc8`, and only the two as-recorded files differ, by the banner on mbp2, after an earlier set had been produced at an intermediate commit with the older
residual label. `-previous-code-edge3.md` is kept as it was: it is the tool before the review round (`e971118`), for the
platform comparison, and carries that tool's wording.
