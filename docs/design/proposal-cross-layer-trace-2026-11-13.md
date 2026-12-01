# Proposal: one trace across tack, ken and goinfer

Status: **proposed**, 2026-11-13. Nothing here is built. Read at tack `d7adef0`, ken `5c1009b` (v1.16.0), goinfer `df6393703`.

## 0. The question this answers

"Why did this run fail, or take this long?" Today that takes three sources read side by side: tack's event log, goinfer's
request log, and nothing at all from ken. The goal is that one command over one session's log shows, per turn, where the
time and the window went: queue, prefill, decode, each tool, each search, and every point where goinfer's cached prefix was
lost.

This is ordinary engineering, not a measurement campaign: no number here is published and no step settles a direction.
Each step lands with tier-0 tests.

## 1. What exists, and what is missing

| layer | records today | missing |
|---|---|---|
| tack | the event log (`events.jsonl`): `request.sent`, `usage` (prompt, reused, prefilled, output, wall), `tool.started`, `tool.finished`, `context.assembled`, `compaction`; the usage table in `index.db` | `usage.prefill_ms` and `usage.decode_tps` are declared in `internal/proto/events.go` but no client fills them (grep finds no writer); no server request id; no tool or search timing as a field |
| goinfer | a `timings` object on every generation response, `/v1/messages` included (`queue_wait_ms`, `ttft_ms`, `prefill_ms`, `decode_ms`; `docs/server.md`, "Per-turn timings and cost"); a request-log line with `reused`, `slot`, `div`, `kv`; a minted `msg_…` id | the log line carries neither the `msg_…` id nor any client id; `slot` and `div` (where the prompt left the cached prefix) are in the log only, not the response |
| ken | nothing per query: `engine.Workspace.SearchWith` returns hits and the mode | stage times, candidate counts, the index generation a query ran against |
| join | `internal/eval/pilot.PairTimings` pairs goinfer's log lines with captured requests **by position**, and pairs nothing when the counts differ | a key |

So most of the data exists. What is missing is one key, three small fields, and a reader.

## 2. Design rules

- **The log is the trace.** No second store, no collector, no exporter. Spans are *derived* from `events.jsonl` on demand,
  like every other view (the "log is the truth" rule). Deleting `index.db` still loses nothing.
- **Nothing leaves the machine.** No OpenTelemetry dependency and no network sink ("local only", "no telemetry"). Ids are
  shaped so an exporter could be added later without changing the log.
- **Durations, never cross-machine timestamps.** goinfer on nobara and tack on the Mac do not share a clock. Each side
  reports its own durations; the only subtraction across machines is duration minus duration (as `PairTimings` does now).
- **Absent is not zero.** A field a server did not report stays nil, as `usage` does today.
- **No new environment reads** in any of the three repos; no new dependency.

**Ids.** Trace id = the session id. A span is named by the `seq` of the event that opens it. The id tack sends to goinfer is
`<session id>.<request n>`, at most 64 characters of `[A-Za-z0-9._-]`. A subagent's session already names its parent, so
its spans hang under the `task` tool call that spawned it.

## 3. Steps

Each step is one PR in one repo and is useful without the later ones.

### T0. tack: record what goinfer already sends (no upstream change)

1. `internal/server/goinfer/client.go`: parse the `timings` object from the final `message_delta` (and from the
   non-streamed body). `server.Usage` gains `QueueWaitMS`, `TTFTMS`, `PrefillMS`, `DecodeMS`, all `*int`.
2. `proto.Usage`: fill `prefill_ms`; compute `decode_tps` from output tokens and `decode_ms`; add `queue_wait_ms`,
   `ttft_ms` and `server_id` (the response's `msg_…`). The OpenAI adapter reads the same `timings` object when present.
3. `proto.ToolFinished` gains `run_ms` (wall time of the tool body, permission wait excluded; the wait is already the gap
   between `permission.requested` and `permission.resolved`).
4. `internal/usage/cache.go`: the new columns; `tack reindex` rebuilds the table.
5. Protocol change, so in the same commit: regenerated Swift types and `proto/fixtures`.

Tests: `goinfertest` scripted SSE carrying `timings`; a turn with no token leaves the fields nil; a replayed session
rebuilds the same usage rows.

### T1. goinfer: a join key, and the cache facts in the response

Filed as the next free G id in DESIGN §13 (G10 if unused), through goinfer's own PR process.

1. **Request id.** Accept `X-Request-Id` on the generation routes. Accept only `[A-Za-z0-9._-]{1,64}`; anything else is
   ignored, not rejected. It is printed in a log line, so the validation is the log-injection guard and gets its own test.
   Echo it as a response header, and print `rid=<id>` and the minted `id=msg_…` on the request-log line.
2. **Cache facts.** A vendor block beside `timings` (experimental until v1.0, like `timings`):
   `"kv": {"reused": n, "slot": n, "match": n, "precision": "…"}`: the same four values the log line prints as `reused`,
   `slot`, `div` and `kv`. `match < slot` means the prompt diverged from the cached prefix at token `match`.
3. Not in this step: peak device memory per request. goinfer's `cost` block is the place for it, and it answers `{}` on
   the default CUDA server (MC3) and on Metal today. Revisit when those count.

tack then sends the header, records `kv` on `usage`, and `PairTimings` pairs by `rid` (keeping the positional path for
logs older than T1).

Tests (goinfer, tier 0): header echoed and logged; a hostile header value never reaches the log; `kv` present on
`/v1/messages` streamed and not; `match` reported on a diverged second turn through the handler, not a unit of the LRU.

### T2. ken: what one search cost

A brief to ken's own session (ken is its sole editor), next free K id.

1. `engine.SearchOptions` gains `Trace *SearchTrace`. When non-nil, `SearchWith` fills it: wall time per stage (lexical,
   query embedding, dense, fusion, rerank), candidates in and out of each stage, the mode actually used, and the index
   generation. Nil costs nothing.
2. No ids and no logging in ken: it is in-process, so tack attaches the struct to the tool call that asked.

tack: `kensearch.Searcher.Search` passes a trace; `tool.finished` for `search`, `symbol` and `find_related` gains
`retrieval` (the trace plus the hits as `path`, line range and score). About 1 KB per search.

Tests: stage times sum to no more than the total; a `bm25` workspace reports no dense stage (absent, not 0).

### T3. tack: the reader

1. `internal/trace`: a pure function from a session's events to a span tree: turn → request (queue, prefill, decode) →
   tool call (permission wait, run) → search stages; child sessions under their `task` call. No I/O, tested on fixtures.
2. `tack trace <session>`: a text waterfall, one line per span, with tokens beside times and a marker on every request
   where `match < slot` ("prefix lost at token N; re-prefilled M"). `--json` prints the tree.
3. A protocol method `trace/get {session}` returning the same tree, so the TUI and the macOS app's context inspector
   (§11.6) render it without recomputing ("thin clients").
4. `tack trace --html <file>`: one self-contained page (inline script and data, no server, no network). Optional; see §5.

### T4. tack eval: the failure table

`tools/calreport` gains per-run columns computed from the span tree and the task manifest:

- wall time split: prefill, decode, tools, permission wait, other;
- prefix losses: count, and tokens re-prefilled because of them;
- retrieval reach: the `seq` at which a file the gold commit touches first appeared in a search result or a `read`, or
  "never" (the gold files come from the mined commit, so this needs no ken change);
- window: peak prompt tokens, compactions, `window_full` stops.

That turns "12 of 36 passed" into "of the 24 failures, N never saw a gold file, M lost the prefix more than K times, …".

## 4. Order and size

| step | repo | depends on | size |
|---|---|---|---|
| T0 | tack | nothing | small |
| T3.1–3.2 | tack | T0 | small |
| T4 | tack | T3.1 | medium |
| T1 | goinfer, then tack | nothing | small each |
| T2 | ken, then tack | a ken release tack pins | small each |
| T3.3–3.4 | tack | T3.1 | small; 3.4 optional |

T0, T3.1–3.2 and T4 need no upstream change and answer most of the question on their own, so they go first.

## 5. Decisions for the owner

1. **Header name:** `X-Request-Id` (proposed), or W3C `traceparent`. The first is simpler; the second only matters if
   an OpenTelemetry exporter is ever wanted.
2. **`kv` block:** always present like `timings` (proposed), or only when the request asks (`"goinfer": {"kv": true}`).
3. **HTML page (T3.4):** build it now, or leave the picture to the TUI and the app.
4. **Hits in the log (T2):** record structured hits on every search (proposed, about 1 KB each), or only in eval runs.

## 6. Not in scope

An OpenTelemetry SDK or exporter; a trace server or web inspector process; sampling device memory during a request;
tracing ken-mcp (the MCP server is a different client, not tack's path); any change to what the model sees.
