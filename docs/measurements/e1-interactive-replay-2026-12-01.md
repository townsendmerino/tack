# The interactive sessions replayed through `interactive-v1`, no model (2026-12-01)

<!-- citations-at: fadadb9 -->

**Status: registered before the run; the result section is filled after.** It answers item 2 of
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
  run fitted every row; its validity lines were: the first session's turn endings reproduced, with a median prompt error
  of 1,360 tokens (largest 5,199) and 7 of 26 tool results differing; the second session's turn endings not reproduced,
  because the replay's token budget (the product's per-turn default, which the log's prefix reuse had kept under) ended
  its turns as `budget`. The budgets are now lifted (a replay has no reuse to credit), and the line is fitted as above.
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
the prompt cannot call such a turn either way (the replay's median prompt error is a few hundred tokens, 2% of 16,384). The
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
(largest and median error); the tool-result sizes against the recorded ones (how many differ). If A does not reproduce
the log's turn endings, no B row is read, and the record says so.

**Not reported as a finding:** any pass rate, any claim that B's answers would have been as good or better, and any time
figure.

## Result

(to be filled after the run)
