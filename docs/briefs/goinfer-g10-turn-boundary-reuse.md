# Brief for goinfer: a new user message re-prefills the whole last turn on Qwen3.5/3.6 (tack's G10)

<!-- citations-at: goinfer 24f3f7604 -->

**From:** tack (DESIGN §13 G10; 2026-12-08). **For:** goinfer's usual process: task doc or brief, then its own session,
then goinfer's gates. Nothing here is a tack change.

## What tack saw

In the live `interactive-v1` run of 2026-12-07 (`docs/measurements/e1-interactive-live-2026-12-07.md`), Qwen3.6-35B-A3B
`q4_k_m` on nobara, the session's usage events show the prefix reused on almost every request inside a turn, and lost
at the start of a turn that followed a turn with tool calls. ken conversation, session `s_01M99H6GE1D622BY9GBWY1V17T`:

| request | what it is | prompt | reused | prefilled | wall |
|---|---|---|---|---|---|
| 20 | inside turn 1 | 17,953 | 17,884 | 69 | 2 s |
| 21 | turn 1's last (its answer) | 19,939 | 17,985 | 1,954 | 83 s |
| 22 | **turn 2's first**, the new user message appended | 21,388 | **0** | 21,388 | **313 s** |
| 23 | turn 3's first, after a turn of one request | 22,840 | 20,992 | 1,848 | 33 s |
| 37 | turn 5's first, after a turn of one request | 23,471 | 21,504 | 1,967 | 66 s |

Turn 1 made 21 requests; turns 2 and 4 made one each. So the loss follows a turn with several assistant messages.

## Why (read from the code, not run)

`internal/chat/chatcore/history.go:QwenAssistant`, under `HistQwen35`, renders an assistant turn with a `<think>` block
(empty with thinking off) when it comes after the last user query (`idx > lq`), and without one before it. That is the
model's own template. Inside a turn the tool results do not move the last query, so each request renders the turn's
earlier assistant messages with the empty block, and the next request extends the cached prefix. When a new user message
arrives, every assistant message of the previous turn drops its block, so the prompt changes at the previous turn's
first assistant message. Everything after that is prefilled again: on nobara at ~110–150 tokens/s, about 5 minutes for
a 20k-token conversation.

## The ask

A way for a new user message not to change how the earlier turns render, on the Qwen3.5/3.6 history rule (and Qwen3's,
if it has the same shape), measured by goinfer for any effect on answers. One shape, for goinfer to judge: with thinking
off and no reasoning in the history, render the empty block on every assistant turn, or on none, so the rendering does
not depend on where the last query is. goinfer knows whether that moves the model off its trained format, and how to
check it.

## How tack would check it

The same drive (`tools/drivesessions`, suite `suite-v1.txt`, `interactive-v1`): request 22's `reused` should be close to
request 21's prompt plus its output, and turn 2's time should drop from minutes to seconds. tack changes nothing to use it.
