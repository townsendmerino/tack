# Task: ideas from "A Visual Guide to Agent Harnesses" — code mode, steering and follow-ups, two parked items (2026-11)

> **Status 2026-11-30: open; nothing built; HA-4 decided (Starlark; follow-ups wait after an abnormal end).** Written by Cowork at Francis's request (chat, 2026-11-30 16:09 PST: "yes one
> task doc in the repo would be great"), after reading Maarten Grootendorst's "A Visual Guide to Agent Harnesses"
> (<https://newsletter.maartengrootendorst.com/p/a-visual-guide-to-agent-harnesses>, 2026-11-30) against tack. Facts read
> at tack main `f214d41`.
>
> **The article** compares Pi, OpenCode, Hermes and OpenClaw against a small teaching harness. Most of what it describes
> is already in tack's design, often in more depth (§0 below). This doc keeps what is left: one idea to screen (code
> mode), one small engineering change (steering, as designed, plus a follow-up queue), and two items parked until the
> features they hang on exist.
>
> **Rigor** (CLAUDE.md, "Rigor matched to stakes"): building code mode and the queue is ordinary engineering. Turning
> code mode on by default settles a direction, so that screen takes a short registration first (HA-3).

<!-- ledger -->
| id | state | next | evidence |
|---|---|---|---|
| HA-1 | in review (tack-product, branch ha1-steering, 2026-11-30) | steering (`session/steer`, DESIGN §6.3) and a follow-up queue in the daemon, red-first tier-0 tests, regenerated Swift types and fixtures, a PR (§2) | — |
| HA-2 | done | built and merged: `[run] code_mode`, `run_script` in Starlark over the read-only tools; the open point decided (no cap inside a script, the usual cap on what it prints); follow-ups merged (#252: cancel label, UTF-8 cut, store failure, memory backstop; #259: the store error class, the note within the room). Decided 2026-11-30 (coordinator): no deterministic per-script memory account for now; Starlark's step limit is deterministic and only a pathological script reaches the 1 GiB backstop. a run the backstop stops should be voided: HA-3's registration is to count and report such runs, found by tools.ScriptBackstopMessage in the result, and if any occur, a Starlark fork with allocation accounting goes to Francis | #243, #252, #259 |
| HA-3 | stopped for good | C17 (§23): tier 1 0 of 3, run_script offered and never called; C18 (§24, a system-prompt line naming it): tier 1 0 of 3 again. Code mode stops for good (Francis, 2026-12-01 08:17); its settings stay off by default | e1-calibration-c17-tier1-2026-12-01.md, e1-calibration-c18-tier1-2026-12-01.md |
| HA-4 | done | Francis decided both (chat, 2026-11-30 16:24 PST: "yes on those decisions both sound great"): Starlark for HA-2's scripts (§1), and a follow-up waits after a turn that did not end normally (§2) | this doc |
| HA-5 | parked | a session-end lessons pass that proposes `.agents/knowledge/` pages or skills for approval (§3); waits for skills | — |
| HA-6 | parked | recency weighting when `search` is scoped to past transcripts (§4); waits for transcripts as a corpus | — |

## 0. Already in tack (so nobody redoes it)

| The article's idea | Where tack has it |
|---|---|
| Append-only session log with parent links, so turns can be reverted and branched (Pi) | §6.2 fork, §6.8 rewind and snapshots |
| Large outputs saved whole; only part goes to the model, which can page the rest (Pi) | §6.3 step 4, `read_output` (`internal/tools/plan.go:readOutputTool`) |
| Steering mid-run (Pi) | §6.3 "Steering" — **designed, not built** (HA-1) |
| Client-server, several clients on one session (OpenCode) | the daemon and its JSON-RPC protocol (§9) |
| Plan mode as a permission rule, tool list unchanged (OpenCode) | §6.3 "Plan mode" |
| Read-only exploration subagent returning a summary (OpenCode, Hermes) | §6.3 "Subagents", behind `[run] subagents`; the explore-then-edit handoff, screened 2026-11-30 and stopped at tier 1 (`docs/measurements/e1-handoff-tier1-2026-11-30.md`) |
| Skills by progressive disclosure: names and descriptions first, the body through a tool (Hermes) | §6.7 "Skills", loaded through a tool so the tool list never changes (§7.2) — not built |
| Compaction with fixed headings and recent turns verbatim (Pi, Hermes) | §7.6, taken from Hermes's compaction on 2026-11-08 |
| Hybrid retrieval (OpenClaw: BM25 + dense, MMR) | ken (BM25 + Model2Vec + RRF + code-aware rerank) |
| Memory files the agent writes (Hermes, OpenClaw) | `.agents/knowledge/` (ADR-007), written only through normal edit approval (§2.5) |

**Not taken:** Hermes's LLM approval judge (tack's guards are rules, and the always-ask guard was frozen on 2026-11-30);
OpenClaw's heartbeat, cron and chat channels (a personal-assistant layer, not a coding harness's job).

## 1. Code mode (HA-2, HA-3)

**The idea** (OpenCode's Code Mode, after CodeAct): instead of one tool call per request, the model writes one short
script that calls several tools, and sees only what the script prints.

**Why it may matter more to tack than to the article's harnesses.** On a 16k window with a local model, each extra
request costs a re-prefill, and each intermediate result takes room until masking or compaction clears it. A script
that greps, reads three hits and prints the ten lines that matter keeps the other output out of the window entirely.
Whether a small local model writes such scripts well enough is the open question, and is what HA-3 measures.

**Scope, kept narrow on purpose:**
- **Read-only tools only:** `read`, `glob`, `grep`, `search`, `symbol` and the other tools whose `tools.Tool.ReadOnly`
  is true. No `bash`, `edit` or `write` inside a script. That keeps the permission engine's questions and the sandbox
  out of it; every call inside a script is one the session could already make without asking.
- **One new tool, `run_script`,** present only when `[run] code_mode` is on. The setting is fixed for a session, so the
  tool list stays stable and the cached prefix holds (§7.2).
- **Budgets count each call inside the script** toward the turn's tool-call budget, and the script gets its own wall-time
  cap.
- **The log** records the script call as one `tool.started` / `tool.finished`, with the inner calls and their full
  outputs in the blob store, so `loop.Rebuild` replays it and the usage table and `read_output` still work.
- **Errors:** a script that fails to parse or run returns an error result with the line, like any bad tool input. On
  goinfer the call is grammar-constrained, but the script body is a string argument, so the grammar does not check it;
  malformed scripts are counted as a mechanism metric.
- **Plan mode and subagents** can use it too, since it only reads.

**Tests (tier 0):** a cassette where a script calls three read-only tools and only its printed output reaches the
model; a script naming `bash` or `edit` refused before anything runs; inner calls charged to the budget; a parse error
returned as an error result; `loop.Rebuild` replaying a session with a script call.

**HA-3, the screen.** Code mode off against on, on E1's calibration tasks, interleaved, at 16,384, on the current E1
model. Metrics: pass rate; requests and prompt tokens per task; malformed scripts; scripts per task. The registration
(question, metric, threshold, stopping rule, what each outcome means) is written and committed before any run, in the
calibration pre-registration's shape. The do-nothing arm is code mode off.

**The script language: Starlark** (`go.starlark.net`; Francis, 2026-11-30, HA-4). Hermetic, with no I/O except the
functions tack hands it, deterministic, and its Python-like syntax is something small models write fluently. It is a
model-facing language, not repo tooling, so CLAUDE.md's "No Python" rule is not in play. It is a new dependency, which
Francis approved with the choice.

**The candidates weighed** (all pure Go with no cgo), kept for the record:
- **Starlark:** chosen, as above.
- **JavaScript through goja:** models know it well; larger surface to restrict.
- **A JSON pipeline** (a list of calls whose inputs can name earlier outputs): the safest and simplest, but it cannot
  filter or loop, which is most of the gain.

**Decided (the session building HA-2, 2026-11-30):** results inside a script are not capped; what the script prints
gets the usual cap on a result (and `fit_window`'s room when it is on). Each inner call counts toward the turn's tool-call
budget, and a script stops at that budget. Its own limits are 60 seconds and 5,000,000 Starlark steps.

## 2. Steering and a follow-up queue (HA-1)

**Today:** a prompt sent while a turn is running is refused as busy (`internal/core/core.go:(*Core).prompt`,
`proto.CodeBusy`). DESIGN §6.3 designs steering, §9.2 names `session/steer`, and Appendix B lists `user.steer`, but
none of it is built. The message-order rule steering needs (tool results first, then text) is already enforced
(`internal/server/rules.go`).

**The two kinds** (from Pi, which separates them):
- **Steer:** changes the running turn. Queued, it enters at the next request boundary, after that request's tool
  results, never inside a tool call — as §6.3 already says. Recorded as `user.steer`.
- **Follow-up:** the next task. Queued until the running turn ends, then it starts a new turn of its own. The current
  turn is not touched. Recorded as an event so a reopened session shows what is waiting.

**Protocol:** `session/steer {session, content}` as §9.2 names it, and a way to queue a follow-up (proposed:
`session/prompt` gains `queue: true`, which returns at once instead of `CodeBusy` when a turn is running; without it,
the busy refusal stays). Regenerate the Swift types and `proto/fixtures`. In the TUI, Enter during a run queues a
follow-up and a second key steers; the app's composer already plans ⌥↩ for steering (§11.4).

**After a turn that did not end normally, a follow-up waits** (Francis, 2026-11-30, HA-4). When a turn is cancelled,
halted, trips a budget or ends `window_full`, a queued follow-up does not start on its own. It stays queued, shown as
such, until the user sends it or drops it, because each of those endings asks the user something first. After a
normal end, it starts at once.

**Tests (tier 0):** a steer sent during a tool call arrives after that call's result in the next request; a follow-up
starts only after `turn.end`; a cancel leaves a queued follow-up queued; `queue: true` never returns `CodeBusy` and a
plain prompt still does; a reopened session shows the queue.

## 3. Parked: a session-end lessons pass (HA-5)

From Hermes's skill learning and OpenClaw's memory flush. After a long session (Hermes uses more than 10 tool calls),
the `-fast` model drafts either a `.agents/knowledge/` page or a `SKILL.md` capturing what the session learned. It is a
**proposal**: shown for approval through the normal edit flow (§2.5), never written or loaded silently. Off in measured
runs, as knowledge pages are (ADR-007). It costs machine time on every long session, so it stays parked until skills
are built, and then needs a tier-1 look at whether the drafts are worth reading. It sits beside "dreaming" in §16.1's
table, in its later column.

## 4. Parked: recency in past-session search (HA-6)

For §7.6's "transcripts as a corpus": a later decision should outrank the one it replaced. OpenClaw decays scores over
30 days. tack can apply a decay by session date to ken's hits on the transcript workspace, with no ken change. Parked
until the transcript corpus exists.
