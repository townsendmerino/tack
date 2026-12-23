# tack — design

> **Status, 2026-12-23: P0 is built and P1 is in progress; §16.1 says what is built, what is behind a setting and what
> is planned.** First drafted 2026-10-16 for the owner's review, before anything was built; sections without an "as
> built" note still describe the plan. Scope: a Go daemon with a CLI and TUI, then a
> native macOS app. A Qt Linux app follows later and is designed for here, not built. One consolidated doc by request:
> it covers the new repo and the changes the design needs in ken, goinfer and aikit.
>
> **tack runs on local models only.** It calls no hosted model. goinfer is its first-class model server; Ollama, LM
> Studio and llama.cpp's server work through one OpenAI-compatible adapter. Claude's part is writing tack's code, through
> Claude Code and vscode-claude on the owner's subscription, not running inside it.
>
> **Revised the same day.** The first draft assumed tack's model would be Claude, called through the API; that
> assumption is gone, along with its sections on API pricing, subscription terms and a Claude Code engine. A cold
> review's findings stay folded in: the sandbox and the daemon's own controls (§6.6), message-structure rules (§6.3),
> the evaluation's statistics and leakage (§15), daemon start-up (§6.1) and packaging (§11.1). The owner's decisions so
> far are marked in §1.
>
> **Revised again, 2026-10-16:** a second review's findings folded in, with the owner's picks — retrieved context
> counts against a cumulative budget, not a per-turn one (§7.2, §7.4); the structural tools fold into `symbol` and
> `read` (§6.5); speed is compared as capped time per task (§15). Also: the log keeps the model's exact output (§6.2),
> compaction never touches the system prompt (§7.6), the ledger counts dead weight (§7.1), rule sections load on the
> first tool of their kind (§2.3), side jobs never evict an open turn's KV (§8.3), `bash` edits are attributed by
> hashes (§7.5), the shell checks commands as they run (§6.6), and the client token is checked once per connection
> (§9.2).
>
> **And again (owner's direction):** the macOS app is one install. It bundles goinfer's server built for Metal and
> ken's embedding model, and downloads a model sized to the Mac on first run; Ollama, LM Studio or a remote goinfer are
> optional (D7, §8.1, §11.11, §11.12).
>
> Facts about ken, goinfer and aikit were read from the trees on 2026-10-16 (ken `611e12c`, goinfer `74716eb4b`).
> Facts about the field are dated and sourced at the end. Anything marked *proposed* is a number or rule to be
> registered before it is measured, not a measurement.

---

## 0. Summary

**What.** A coding agent for the Mac that runs entirely on local models, with one long-lived daemon per user, driven
from a terminal or a native app. It is built on the owner's own stack: **ken** for code search and context, **goinfer**
for inference, **aikit** under both. Nothing leaves the owner's machines: no hosted model, no API key, no telemetry.

**Why it can be good.** Local agents stumble on two things. The window is small, so long tool schemas and whole-file
reads crowd out the work; and small models emit malformed tool calls that break the session. tack is designed against
both. ken puts the right few thousand tokens in the window instead of whole files, and goinfer constrains every tool
call so it cannot be malformed: on the agent transcript goinfer measured, a 7B model's unusable calls went from 14 of
111 to 0.

**The bets**, in the order they get tested:

1. **Context the user can see.** Every request's contents are recorded in a ledger: what is in the window, where it
   came from, whether it is stale, how many tokens it took, whether goinfer reused it from its cache. The user can
   inspect it, pin items and exclude them.
2. **The right context for a small window.** tack is designed for a 16k-token window, the size of the one agent setup
   goinfer has measured working. Retrieval goes through ken and symbol-level reads; tack's own fixed prompt has a hard
   budget; long instruction files are read by section.
3. **Fast turns on local hardware.** Context assembly is append-only, so goinfer reuses its cached prefix and a turn
   prefills only its new tail. The research part (approximate reuse of KV after a context change) comes last, and only
   if measurement shows the exact part leaves a gap.

**Where the model runs, for the owner.** goinfer's records show one configuration measured to work under a real
agent's tool schema: Qwen2.5-7B-Instruct `q4_k_m` on nobara's RTX 2070 SUPER (8 GB), with a 16k window. On the 16 GB
Mac, 3B models were too small, and a 7B did not fit the memory actually available on the CPU path. So the owner's
default is tack on the Mac with its model served from nobara over the tailnet, until E0 finds a Mac configuration that
works (§8).

**For everyone else, one install (D7).** The macOS app carries goinfer's server built for Metal and ken's embedding
model inside it, and on first run downloads a model sized to the Mac's memory (§11.12). Nobody installs goinfer, ken or
anything else separately; Ollama, LM Studio and a remote goinfer are optional.

**Order.** Daemon and CLI first (P0–P3), then the macOS app (P4–P5), then research (P6). Each phase ends on a measured
exit criterion, and each can be dropped without stranding the ones before it (§16).

**Repositories.** One new repo, `townsendmerino/tack`, holding the daemon, the CLI/TUI and the apps (`apps/macos/` now,
`apps/linux/` later). ken, goinfer and aikit stay separate and gain tagged additions that tack pins (§4).

**Measure the models first.** E0 (§15.1) measures which local models can run tack's loop on each machine, how fast,
and in how much memory, before the loop is built around them.

---

## 1. Decisions

| # | decision | answer | where | status |
|---|---|---|---|---|
| D1 | build tack, or extend an existing agent | build tack | §2.4 | **decided** 2026-10-16 |
| D2 | repo layout | one new repo for the daemon, CLI and both apps | §4 | **decided** 2026-10-16 |
| D3 | name | tack | — | **decided** 2026-10-16 |
| D4 | visibility and license | public, MIT, from 2026-11-10 (ADR-008, replacing "private until P2's exit, then public, MIT" of 2026-10-16) | §4.4 | **decided** 2026-11-10 |
| D5 | minimum macOS | macOS 26 (Tahoe); Apple silicon only | §11.1 | **decided** 2026-10-16 |
| D6 | how the daemon reaches ken | in-process, through a public ken engine package, from the start | §12 | **decided** 2026-10-16 |
| D7 | how tack gets its model server | the app bundles `goinfer-serve` (Metal) and runs it as a supervised child: one install, nothing else to set up. A remote `goinfer-serve` (nobara) and other local servers are optional; the owner's own default is nobara until E0 finds a Mac setup that works | §8 | **decided** 2026-10-16 |
| D8 | client protocol | own JSON-RPC over a Unix socket; ACP as an adapter; WebSocket for a remote daemon later | §9 | **decided** 2026-10-16 |
| D9 | Apple Developer Program | the owner is a paid member with Xcode; signing and notarization from P4 | §11.11 | **decided** 2026-10-16 |
| D10 | evaluation machine time | night hours per box for E0 and E1, set by the owner after the pilot | §15.2 | open |
| D11 | TUI quality bar | product-quality basics: it is the daily driver until P4, and the only UI on nobara | §10 | **decided** 2026-10-16 |
| D12 | model servers | local only: goinfer first-class; Ollama, LM Studio and llama.cpp's server through one OpenAI-compatible adapter | §6.4 | **decided** 2026-10-16 |
| D13 | E1 size | 60 tasks with a pass-rate margin of about 14 points, or about 120 for about 10; decided after the pilot. **For P1, decided 2026-11-18 (owner): the 20-task screen, margin about 29, about two hours (the registration, Amendment 1).** D13 stays open for P2 | §15.3 | P1 closed, P2 open |

---

## 2. Why build it

### 2.1 What already exists

- **ken** — semble-compatible hybrid search (BM25 + Model2Vec + RRF + code-aware rerank), pure Go, one static binary.
  In hybrid mode it measures 0.967 (natural-language) and 0.995 (symbol) recall@10 on semble's 1,251-query benchmark,
  at a median of 4,120 tokens per natural-language query against 189,773 for grep + Read, about 46× fewer (ken
  `docs/BENCH.md`). Watch mode republishes the index 2 s after a change. `ken-mcp` serves ten tools (`search`,
  `find_related`, `definition`, `references`, `callers`, `outline`, `symbols`, `status`, `recently_changed`,
  `reindex_db`); fifteen languages get structural enrichment.
- **goinfer** — pure-Go inference on CPU, Metal, CUDA and WebGPU; the Metal path is cgo-free (aikit binds Metal through
  purego). Its server speaks what an agent needs: `/v1/messages` with tools, `tool_choice` and streaming,
  `/v1/messages/count_tokens`, `/v1/chat/completions`, `/v1/responses`. Claude Code and opencode have both been run
  against it end to end (`docs/integrations/claude-code.md`, `docs/integrations/opencode.md`), and `serve check`
  predicts whether a checkpoint holds up under an agent's tool schema. Tool calls are grammar-constrained even with two
  or more tools, default-on (`docs/tasks/task-tool-grammar-union-2026-09.md`). A session LRU reuses the longest
  matching prefix across turns (`internal/serveapp/sessions.go:sessionLRU`), `-session-dir` persists sessions across
  restarts, and the KV re-architecture (paged, content-addressed, tiered) has KV0–KV3 shipped
  (`docs/tasks/task-kv-architecture-2026-10.md`).
- **aikit** — the retrieval and kernel primitives under both.
- **`goinfer/demo/agent`** — a two-phase local agent: goinfer's constrained decoding picks a tool call, ken answers it
  over MCP, the model writes a grounded answer (`demo/agent/agent/agent.go`). It is the smallest working version of this
  idea, fully offline.

### 2.2 The field, October 2026

- **Local agents today are general harnesses pointed at a local server**: opencode, Crush, Aider and others, over
  Ollama, LM Studio or goinfer. goinfer's own integration work hit both of the classic local problems. One is a harness
  that does not know the served window: opencode never compacts unless told the server's context limit
  (`docs/integrations/opencode.md`). The other is malformed tool calls, measured in
  `docs/measurements/tool-call-failure-t0-2026-09-23.md` and fixed at the server by constrained calls
  (`docs/measurements/tool-union-2026-09-24.md`). The first is a harness problem, and it is tack's to solve.
- **A native app with parallel agents is now table stakes.** OpenAI's Codex macOS app (Feb 2026) runs agents in
  parallel threads on git worktrees, reviews diffs with comments, schedules automations, loads skills, and sandboxes at
  the system level.
- **"Context engine" is already a marketed category.** Augment ships its Context Engine as an MCP server for any agent
  (Feb 2026), local or hosted, and reports fewer tool calls and turns with it. tack's claim is narrower: context that is
  local, open, inspectable, measured, and fitted to a small window.
- **ACP** (Agent Client Protocol, from Zed) is the editor-to-agent standard: JSON-RPC 2.0 over stdio, editor spawns the
  agent. Zed, Neovim (CodeCompanion, avante), Emacs (agent-shell) and others host it; JetBrains support was in progress
  as of March 2026; Gemini CLI, Goose, Copilot CLI, Cline and OpenHands implement it.

### 2.3 What local means for tack

- **No hosted model.** tack calls no cloud model and sends no telemetry. It uses the network only to download models
  the owner asks for, for web tools he turns on, and to reach his own model server on nobara over the tailnet.
- **Claude writes tack; it does not run in it.** Claude Code and vscode-claude, on the owner's subscription, write
  tack's code, as they write goinfer, ken and aikit. That is ordinary use of Claude Code, open source or not.
- **The hardware is the budget.** Two machines: the M1 Pro MacBook (16 GB, macOS 26) and nobara (Ryzen 7 3700X, RTX
  2070 SUPER 8 GB). goinfer's measured agent configuration runs on nobara: Qwen2.5-7B-Instruct `q4_k_m` with
  `-backend cuda -ctx 16384`, using 6,824 of 8,192 MiB of VRAM, with all eight `serve check` rows passing, the
  harness-scale tools row included. The same card runs a dense 7B at `-ctx 20000` and refuses one at `-ctx 24576`. On
  the Mac, 3B was too small and a 7B `q3_k_m` did not fit the memory actually available on the CPU path; nothing
  between 3B and 7B has been tried, and Metal has not been tried for agent use (all from goinfer's
  `docs/integrations/opencode.md`, "Picking a model").
- **The window is the constraint everything answers to.** tack is designed for a 16k-token window and must stay useful
  there:
  - **tack's fixed prompt** — system instructions plus tool schemas — has a hard budget of a fifth of the served
    window: 3,276 tokens at 16k, more on a larger window (owner, 2026-10-16, ADR-003; to be reconsidered as goinfer
    serves larger windows). For scale, goinfer's census found Claude Code's first request, with its 24 built-in tools, is 19,692 tokens: more than
    the whole window (`docs/integrations/claude-code.md`).
    Measured: tack's largest fixed prompt, an edit task's with ken, `edit_lines` and `recently_changed` (its system prompt
    and every tool, `done`, `symbol` and `edit`'s symbol and line forms included), is 1,254 tokens (`TestFixedPromptBudget`,
    2026-11-08); 1,197 without `recently_changed` (2026-10-25); 1,159 without that or the line form; without ken, line
    edits or `recently_changed`, as in every calibration arm, it is 1,024, and
    P0's read-only set measured 447 on 2026-10-16. opencode 1.19.0's own system prompt
    and tool schemas, before any instruction file, are 11,180 tokens with the same Qwen2.5 tokenizer: about 9 times
    tack's largest, and 68% of a 16k window. With ken-mcp's schemas they are 14,694 (E1 pilot smoke, 2026-10-16;
    `docs/measurements/e0-mac-2026-10-16.md`).
  - **Long instruction files are read by section.** goinfer's `CLAUDE.md` is 44 KB, about 11,000 tokens: two-thirds of
    the window on its own. ken's is 28 KB. Above a budget (*proposed* 15% of the window, cumulative until the next
    compaction), tack loads a file's headings, its first section and any section marked `<!-- tack:always -->`. Other
    sections arrive two ways, and only if they are not already in the window: through ken, from the user's message; and
    deterministically, when the first tool call of a matching kind is about to run — a `git` command brings in the
    sections on staging and committing, `go test` the sections on testing, an edit to `*_test.go` the same. Matching
    uses headings by default and a `<!-- tack:on bash:git -->` style marker where a file wants to be exact, since a
    semantic search over "fix the rename bug" will not find the rules about `git add`. The inspector shows which sections
    are in. Whether a local model still follows the rules is measured: E1 counts instruction violations.
  - **Every retrieval is budgeted** as a share of the window, not as a fixed count (§7.3, §7.4).
- **Time is the cost.** With no bill, the measure of a run is time. Agent turns are prefill-heavy: the two opencode
  turns goinfer measured had 7,165 and 7,399 input tokens against 44 and 16 output. So prefix reuse (§7.2) matters more
  than decode speed, and goinfer's Metal prefill gap is the biggest single lever on the Mac (risk R4).

### 2.4 Build tack

**Decided (D1): build tack.** ken-mcp and goinfer keep serving other agents regardless (§12, "one engine, two faces"),
but tack extends no other agent. Owning the loop is what makes the bets possible: composing every request so goinfer's
prefix reuse hits (another harness's prompt layout decides that — goinfer's census found Claude Code's per-conversation
hash at token 22 stops conversations sharing their preamble); the ledger; the fixed-prompt budget; goinfer-specific
controls (fit plans, the memory guard, load and unload); and the native app.

### 2.5 Ideas from DevBox

RudderStack open-sourced DevBox (MIT) in October 2026: a self-hosted harness that takes a Linear ticket to a draft pull
request inside a cloud sandbox, on OpenAI or Anthropic models. Its authors report it opens about 35% of their internal
pull requests, with about 80% of its pull requests merged. It is a different product from tack: a shared background
service for a whole engineering org, written in TypeScript on LangChain's DeepAgents, with hosted models. tack takes no
code from it. Four of its design choices look worth carrying over. Each is *proposed*, and each would be measured before
it is fixed.

- **Fixed stages, with a gate before code.** DevBox's first version let a coding agent (Codex CLI) drive the whole task,
  and its author reports that this often went somewhere unexpected. It now runs orient, plan, plan review, implement and
  self-review in that order, and writes no code until the plan passes review. tack's plan mode (§6.3) is the user's gate;
  this would add a model's review of the plan before the user sees it, and a fixed order for an edit task. A 7B model is
  more likely to wander than the frontier models DevBox runs, so the case may be stronger for tack than for DevBox. E1
  could compare a staged arm with the free loop. Costs to watch: each stage boundary is a request whose prefix must
  still be reused (§7.2), and a review stage spends window.
- **A model per stage.** DevBox sets the model and reasoning effort per stage. tack already has roles (§6.4: `main`,
  `small`, `summarizer`); `planner` and `reviewer` would use the same mechanism, for example thinking on, or a larger
  model on nobara, for the plan and its review, and the `-fast` alias for edits. Two models resident at once may not fit
  on the 16 GB Mac (§2.3), so this is mainly a nobara or larger-memory option.
- **Self-review of the diff.** Before a write task ends, the model reads its own `git diff` against the task and either
  fixes what it finds or says what it left undone. It is cheap, and E1 can count what it catches. But C6's nudges have
  mostly gone unheeded by Qwen3-8B (pre-registration §12.17, §12.18), so it needs a tier-1 check first.
- **Learnings land in the repo as reviewed text.** DevBox reads `AGENTS.md`, `CLAUDE.md` and `.agents/knowledge/`
  before every task, and adds what it learned there as a commit on the pull request, reviewed like code. tack reads the
  first two already (§6.7) and should read `.agents/knowledge/` too when it exists. Writing back would keep a repo's
  memory versioned and visible instead of in tack's own state, and ken indexes it like any other file. Two cautions: a
  growing file eats the instruction budget (§2.3), so learnings belong in their own sections or in `.agents/knowledge/`
  files read on demand; and every addition goes through the normal edit approval, never written silently. How the
  pages are kept true, loaded and consolidated is in §6.7, "Memory across sessions".

**Already covered.** DevBox keeps real tokens out of its sandboxes: they hold placeholders, and an egress proxy swaps in
the real ones on the way out. tack calls no hosted model, so it holds no model key, and §6.6 denies commands the network
and the usual secret files. If `web_fetch` or an MCP server later needs credentials, that proxy pattern is the one to
reach for.

**Their caveat applies here with more force.** DevBox does best on small, well-defined tasks and struggles with vague
tickets and large unspecified features. On a local model, the app should help the user scope a task tightly.

**Where they are tracked.** The self-review and the staged plan are C6 screen candidates
(`docs/measurements/e1-calibration-c6-status-2026-10-21.md`, "Candidates, not registered"); reading
`.agents/knowledge/` is **decided** for P1's instruction-file step (ADR-007, 2026-11-08; `docs/design/p1-notes.md`, step 5).

---

## 3. Goals, non-goals, principles

**Goals for v1**

- G1. A coding agent that works well on local models on the owner's machines, in the terminal and in an app.
- G2. The context ledger and inspector.
- G3. Measured task success, time and tokens against a grep-only arm and against an established local agent (opencode)
  on the same model and server.
- G4. Never makes the Mac swap.
- G5. Safety: permission engine, sandbox, budgets, one-command halt.

**Non-goals for v1:** hosted models of any kind; iOS, Windows, a Linux GUI (designed for, §18); cloud runners;
multi-user daemons; an editor (tack opens files in the owner's editor); model training; the Mac App Store; telemetry.

**Principles**

1. **Local only** (D12).
2. **Small window first.** Every design choice is judged at a 16k window with a 7B-class model.
3. **Thin clients.** The daemon parses markdown, computes highlight spans and diffs, counts tokens and time, and owns
   all file access. Clients render. Reasons: the Qt app later; a remote daemon later (the app on the Mac driving a daemon
   on nobara); one place to test.
4. **The log is the truth.** A session is an append-only event log. Every other store is a cache rebuilt from logs.
5. **Append-only context.** Between compactions a request only grows at its tail, which is what lets goinfer reuse its
   cached prefix (§7.2).
6. **Measured or labelled.** Any number the product shows about itself is a measurement with its method, or carries the
   word *estimate*. Claims are pre-registered as in goinfer and ken (§15).
7. **One engine, two faces.** ken's engine serves tack in-process and every other agent through ken-mcp. Retrieval
   improvements land in ken, not in tack.
8. **Never swap; always stoppable.** A model loads only when goinfer's own fit plan says it fits; every session has
   budgets; one command halts everything.
9. **Pure Go where it is cheap.** The daemon is one static Go binary with no cgo. goinfer runs as its own process
   (§8.1).

---

## 4. Repositories

### 4.1 Layout

```
tack/
├── go.mod                   module github.com/townsendmerino/tack
├── cmd/tack/                the one binary: CLI, TUI, daemon, ACP adapter, eval
├── internal/
│   ├── core/                the daemon as a library; hosted by the daemon and by --no-daemon
│   ├── daemon/              socket server, peer-credential check, launchd / systemd glue, auto-spawn
│   ├── proto/               protocol types (source of truth); schema and Swift emitters
│   ├── store/               event log (JSONL), content-addressed blob store, SQLite index
│   ├── loop/                agent loop, compaction, subagents, budgets
│   ├── server/              goinfer/ (Messages API) and openai/ (OpenAI-compatible local servers)
│   ├── models/              goinfer supervisor, remote servers, the model registry, the small jobs
│   ├── window/              the context ledger, assembly, auto-context, staleness, instruction-file sections
│   ├── tools/               fs, edit, bash, search, symbol, web, mcp, todo, task
│   ├── perms/               rules, shell parsing, sandbox profiles, secrets deny-list
│   ├── render/              markdown to blocks, highlight spans, diff hunks
│   ├── tui/
│   ├── acp/
│   └── eval/
├── apps/
│   ├── macos/               XcodeGen project.yml, Sources/, Tests/, its own CLAUDE.md
│   └── linux/               later: Qt 6, CMake, its own CLAUDE.md
├── proto/fixtures/          golden protocol transcripts that every client tests against
├── eval/                    task manifests; oracles kept out of the agent's view
└── docs/                    design/ (DESIGN.md, this doc; DECISIONS.md), measurements/
```

### 4.2 Why one repo for the daemon and both apps

- The protocol is the contract every client depends on. With the clients beside the daemon, a protocol change and its
  fix in each client land in one commit, and every client runs the same fixtures in the same CI run. Generated Swift (and
  later C++) types regenerate in that commit; CI fails if they are stale.
- A separate app repo would make every protocol change a coordinated release across repos, and C++ cannot consume a Go
  module, so the Qt side would end up with copied generated headers.
- Per-directory `CLAUDE.md` files carry each toolchain's rules. Per-component tags (`v0.x` for the Go module,
  `apps/macos/v0.y` for the app) give each its own cadence, as goinfer already tags `demo/agent/`.
- CI (`.github/workflows/ci.yml`): the Go job runs on Linux and macOS runners (the sandbox, launchd and Keychain code is
  darwin-only; the Swift fixture check) for every pull request, and for every push to `main` that touches more than docs
  and eval records. `main` requires both jobs' checks, and pull requests merge by auto-merge when they pass.
  From 2026-10-19 until the repository went public (ADR-008) the macOS runner ran only on a dispatch or a tag. An app job,
  only when `apps/macos/` or `internal/proto/` change, comes with the app (P4).
- Split later only for a separate team, or if Qt licensing or CI cost starts slowing the Go side.

### 4.3 Why not inside ken or goinfer

- **ken** is "fast hybrid code search for agents", a semble drop-in with its own users, and its `CLAUDE.md` makes ken's
  Claude Code its sole editor. A harness would widen its scope and its dependencies (TUI, model servers, Swift). tack
  consumes ken.
- **goinfer**'s rules are tuned for an inference engine: seven modules, provenance-gated benchmarks, a night queue,
  timing locks. A harness's day loop would fight them. `demo/agent` stays the small offline demo.
- **aikit** is a primitives library; nothing harness-shaped belongs in it.

### 4.4 Who edits what, and the repo's working rules

- **tack:** Cowork and vscode-claude, a branch per track, merged when the track is done. Work moves between them through
  a gitignored `HANDOFF.md`, written on request.
- **ken changes (§12):** a brief handed to ken's Claude Code, its sole editor per ken's `CLAUDE.md`. Each lands as a
  tagged ken release that tack pins.
- **goinfer changes (§13):** goinfer's usual process — task doc or brief, vscode-claude, goinfer's gates.
- **Visibility and license (D4, decided 2026-11-10, ADR-008):** public under MIT, like ken. The repository opens before
  P2's exit, so before the context bets have a measured answer; the README says so and makes no claim beyond the records.
- **tack's `CLAUDE.md` starts with the owner's standing rules:** the day loop is seconds (a touched-files checker, in
  Go); long runs go on a night queue; stage files by explicit path; no Python, and as little shell as possible; code is
  cited by declaration, never by line; a skip is not a pass.

---

## 5. Architecture

### 5.1 Picture

```mermaid
flowchart LR
  subgraph Clients
    APP["macOS app (SwiftUI)"]
    TUI["tack TUI / CLI"]
    ACPC["tack acp: Zed, JetBrains, Neovim, Emacs"]
    QT["Linux app (Qt, later)"]
  end
  subgraph D["tack daemon (one per user)"]
    PROTO["protocol server: JSON-RPC over a Unix socket"]
    SESS["sessions: event log + blobs"]
    LOOP["agent loop"]
    WIN["context window: ledger + assembly"]
    TOOLS["tools + permissions + sandbox"]
    KEN["ken engine (in-process)"]
    MOD["model servers + supervisor"]
  end
  APP --> PROTO
  TUI --> PROTO
  ACPC --> PROTO
  QT --> PROTO
  PROTO --> SESS
  SESS --> LOOP
  LOOP --> WIN
  WIN --> KEN
  LOOP --> TOOLS
  LOOP --> MOD
  MOD --> GL["goinfer-serve on the Mac (child process)"]
  MOD --> GR["goinfer-serve on nobara (tailnet)"]
  MOD --> OTH["Ollama, LM Studio, llama.cpp server"]
```

### 5.2 Processes

| process | count | lifetime | owns |
|---|---|---|---|
| `tack daemon` | one per user | LaunchAgent (app) or auto-spawned (CLI) | sessions, loops, tools, ken engines, the store |
| `goinfer-serve` on the Mac | zero or one | bundled in the app (and in the CLI install); a child of the daemon; starts on demand, stops after idle | the local model and its KV |
| `goinfer-serve` on nobara | zero or one | a service on nobara, outside tack's control | the model and its KV on the GPU |
| other local servers | as the owner runs them | outside tack's control | their models |
| user-configured MCP servers (P5) | per config | children of the daemon | their tools |
| tool subprocesses | per call | under the sandbox | nothing |
| clients | any number | independent of sessions | nothing durable |

### 5.3 Where things live

Exact paths (`internal/config/config.go:Path`, `internal/config/config.go:StateDir`). Settings come from `config.toml`
and CLI flags, never environment variables (`XDG_CONFIG_HOME` and `XDG_STATE_HOME` are not read):

- `~/Library/Application Support/tack/` on macOS, `~/.local/state/tack/` on Linux (overridable via `state_dir` in
  `config.toml`, absolute or `~/…`) — `daemon.sock` (0600, in a 0700 directory), `daemon.lock`, `client.token`,
  `trust.json`, `sessions/<id>/events.jsonl`, `blobs/` (sha256-addressed: file pre-images, large tool outputs, images),
  `index.db` (SQLite, derived), `logs/`, `HALT` (§6.6), and the supervised `goinfer-serve`'s `-session-dir`. Sandboxed
  commands can neither read nor write any of it (§6.6).
- `~/.config/tack/config.toml` on every platform (overridable via `-config`) — user settings, shared by the CLI and
  the app (the app edits them through the daemon). Every file or directory setting in `config.toml` must be absolute or
  under `~/` (`binary` may also be a bare program name on `PATH`).
- Remote server bearer tokens — **today:** `token_file` in `[servers.<name>]`, an owner-only (`0600`) file read by
  `internal/config/config.go:ReadToken`. **Planned for P4:** the macOS Keychain, written and read by the daemon only
  through `Security.framework` called with `purego` (no cgo, and no secret on a command line).
- In a repo — tack reads `AGENTS.md`, `CLAUDE.md` or `CONTEXT.md` (§2.3 on their size), `.agents/knowledge/` (when
  `[run] knowledge` is on, ADR-007), `.claude/skills/` (planned), and an optional `.tack/config.toml` (§6.6); ken keeps
  its own `.ken/` snapshot and `.kenignore`.

---

## 6. The daemon

### 6.1 Lifecycle

- **Start.** The app registers a LaunchAgent with `SMAppService.agent(plistName:)` that runs the bundled copy of the
  binary, `tackd` (§11.1). `KeepAlive` is `{SuccessfulExit: false}`: launchd restarts the daemon after a crash, not after
  a clean exit. On CLI-only installs, the first `tack` that finds no daemon spawns `tack daemon` detached (the same
  binary), the way build-tool daemons start; `tack daemon install` writes a LaunchAgent for CLI users who want it at
  login.
- **One per user.** The lock is `daemon.lock`, held with `flock` for the daemon's lifetime; the socket is removed and
  re-created only under it, so two CLIs that both find a stale socket cannot both start a daemon. A second daemon that
  cannot take the lock exits 0, which launchd does not restart, and names the version holding it. Both install paths use
  one LaunchAgent label: `tack daemon install` refuses when the app has registered the agent, and the app reads
  `SMAppService.status`, including the state where the owner switched tack off under Login Items, and says so.
- **Versions.** `initialize` exchanges an integer protocol version; the daemon serves its own and the previous one. When
  the app updates, it re-registers the agent and the daemon restarts at its next idle moment (no turn running). A CLI
  newer than the daemon warns and works at the daemon's version. `tack doctor` reports a mismatch.
- **A changed config.** The daemon keeps the config it read at start and records the file's SHA-256
  (`config.Config.Digest`). When the file changes afterwards, appears (the daemon started without one) or disappears,
  anything that would build a session with the old config is refused with `CodeConfigChanged` and a message naming the
  file and the restart (`tack daemon stop`; the next client starts a new daemon): `session/new`, reopening a session that
  is not loaded, and `session/fork`. Reloading in place is not done: the core's options are read without a lock by
  every session. Sessions already loaded run on with the config they started with. The check compares bytes, so a
  comment or whitespace edit counts, and an editor that saves by delete-and-rewrite can make it fail for a moment; files
  the config only names (instruction files, read lists) are not covered. `daemon/status` says so (`config_stale`), and
  so do `tack daemon status`, `tack doctor`'s daemon line, and the TUI's status line ("daemon running with an older
  config"), which asks every 10 s. `tack run` without `--daemon`, which the eval and pilot runners use, builds its own
  core from its own config and has no such check.
- **Crash recovery.** On start, a session whose last event falls inside a turn is marked `interrupted`. A tool call with a
  `tool.started` and no `tool.finished` is recorded as *outcome unknown* and is never re-run automatically: a shell
  command may have had side effects. On resume the model gets an error result for that call saying so (§6.3). The user
  resumes, rewinds or forks.
- **Shutdown.** SIGTERM drains running tool calls within a grace window (the ken-mcp `KEN_MCP_SHUTDOWN_GRACE` pattern),
  records state and exits. A second signal kills immediately.
- **A launchd lesson carried over from goinfer:** a `launchctl submit` job restarts itself on exit (goinfer
  `CLAUDE.md`). tack's agent sets `KeepAlive` deliberately, as above, and `tack daemon stop` unloads the agent before
  stopping the process.

### 6.2 Sessions and the event log

- **A session** has an id, a workspace root, a model and server, a mode, a parent (for forks and subagents), a title,
  timestamps and a status.
- **Events** (Appendix B) carry a dense per-session `seq`, a timestamp, a type, a payload and a `cause` (the seq they
  answer). Token-level `assistant.delta` events are live-only. `assistant.message` persists the model's **exact raw
  content blocks**, byte for byte: rebuilding a session's history from the log must reproduce the prompt exactly, or
  goinfer's cached prefix for it is lost. Parsed blocks and highlight spans are derived by `internal/render` when
  clients ask, and cached in `index.db`, so the log never depends on a lexer or a theme.
  Every change a client can make — mode, model, pins, excludes, evictions, steering, halts, repo trust — is an event, so
  replaying the log rebuilds the state (principle 4).
- **Durability.** Append to `events.jsonl`; fsync at turn boundaries and before every tool starts — enough for the
  recovery rules above, without an fsync per token.
- **Derived state.** `index.db` holds session metadata, the usage table and full-text search over messages. Deleting it
  loses nothing (`tack reindex` rebuilds it).
- **Subscriptions.** `session/subscribe {session, from_seq}` replays, then streams. Any number of clients can watch one
  session: start it in the app, check it from the CLI.
- **Fork and rewind.** `session/fork {session, at_seq}` makes a child that shares the parent's prefix by reference.
  Rewind is a fork plus restoring files from checkpoints (§6.8).
  - **As built:** the child's log holds the parent's first `at_seq` events **copied, byte for byte, with the same seqs and
    times**, not shared by reference (blobs are shared by hash). Only its `session.created` differs: it also carries `fork_of`
    and `fork_at`, which the usage table reads to leave the copied events out, so each request is counted once. A fork is not
    a subagent (`parent` stays empty). The cut must leave the history whole: a seq the log has, not inside a turn (after a
    `turn.end`, or `1` for the bare start). The parent's log is only read, so a running parent is untouched. The method needs
    the client token. By reference would save disk, nothing else, and every reader of a log would have to follow the chain;
    say so if the owner wants it. Appendix B's `session.forked` is not written: a fork changes nothing in the parent.
- **Export.** `tack sessions export <id> --md` renders a transcript. The exported transcripts form a ken corpus (§7.6).

### 6.3 The agent loop

One turn:

1. Take the user's message and attachments.
2. Assemble the request (§7): the stable prefix, the history, then the tail (context updates, retrieved instruction
   sections, auto-context, the message).
3. Send and stream; emit `assistant.delta` live.
4. For each tool call: validate the input against the tool's schema, ask the permission engine, and run what is approved
   in the order the model emitted it. Adjacent read-only calls may run concurrently, but never ahead of an earlier write.
   Output streams to clients. Results are truncated for the model (head and tail, plus a handle `read_output` can page);
   the full output goes to the blob store.
5. Append the results and repeat until the model ends the turn, a budget trips, or the user cancels.

Around the turn:

- **Steering** (built; `session/steer`). A message sent mid-turn is queued and enters at the next request boundary,
  after that request's tool results in the same user message, never inside a tool call, recorded as `user.steer`
  (`internal/loop/steer.go`). Steering the turn ends before delivering goes back to the user as a waiting follow-up
  (`waiting: true`): it was written for the turn that ended, so it never starts as a turn of its own.
- **Follow-ups** (built; `session/prompt` with `queue: true`). The next task, sent while a turn runs: queued as
  `followup.queued` and started as a turn of its own once the running turn ends normally (`end_turn` or `done`), the
  first that is not waiting. After any other ending (cancelled, halted, a budget, `window_full`) every follow-up queued
  so far waits, shown as queued, until the user sends or drops it (`session/followup`), through later turns too, since
  each of those endings asks the user something first (Francis, 2026-11-30). A plain `session/prompt` while a turn runs
  is still refused as busy. A reopened session's queue is read from its log, waiting as it was: what was queued before
  a `turn.end` that is not normal waits, and so does what was queued in a last turn the log holds no `turn.end` for
  (`internal/core/followup.go`).
- **Cancel.** Stops generation (goinfer's cancel) and kills running tools: their process group, and every process
  left inside the command's sandbox (§6.6, "Halt"); partial output is recorded, and each open call gets an error result
  (below).
- **Budgets** per session and per turn: tokens, wall time, tool calls, consecutive errors. A trip ends the turn with
  `budget.exceeded` and asks the user. Tokens are what the server computed (prefilled plus output). *Proposed*
  defaults, in `config.toml`'s `[run]`: per turn 40 requests, 100 tool calls, 30 minutes, 200,000 tokens, 8 failed
  calls in a row; per session 2,000,000 tokens and 1,000 tool calls.
- **Preflight** (`[run] preflight`, off by default). At a session's first turn, before any request, the workspace's
  build check (`internal/tools/buildcheck.go:BuildCheck`, the one `tack doctor` runs) runs once in the session's own
  sandboxed shell. That check only ever builds: the `build` the owner declared for the workspace in `[[verify]]`, else
  `go build` in a Go workspace, else none, with a note. It never runs `[[verify]]` `commands`, which may be the task's
  own tests: a suite that fails before the fix would read as the environment's failure. Its result is a `preflight` event in the log and never enters the conversation, so the model's
  requests are the same bytes with it on or off (`internal/loop/preflight_test.go`); it is therefore not an eval arm
  setting. A failure the environment caused (`internal/shell/envfail.go:EnvironmentFailure`: a missing program, or
  the Go toolchain's own report of a sandbox refusal or a network fetch) ends the turn `environment` before any
  request, so it is never charged to the model, and `tack run` exits 8. A failure the code caused, a hang to the cap
  included, is recorded and the turn goes on. The check's time is not counted against the turn's wall budget: the
  budget's clock starts after it, and it is the turn's only clock (`internal/loop/loop.go:Run`; `turn.end` records no
  duration).
- **Profiles.** `[run] profile` names a measured combination of the loop's on-or-off settings
  (`internal/config/config.go:Profiles`). `bundle-v1` is the bundle as calibration §12.25 adopted it: `fit_window`,
  `stop_repeats`, `result_notes`, `instructions_head`, `refuse_duplicate_edits`, `verify_done` and `edit_tolerances`.
  A config with no profile gets `bundle-v1` for a task tack runs itself (the daemon's sessions get `interactive-v1`, below), measured only under the E1 calibration conditions (Qwen3-8B at 16k, Go
  edit tasks in auto mode, the pilot's budgets and sampling); `none` turns all seven off. A setting the file gives
  overrides its profile's value. `snapshots` is its own setting, on by default; every other switch stays off unless
  set. A measured profile is never edited; a changed combination gets a new name. The E1 runners pin `none` and name
  each arm's settings, so a re-run of a registered arm builds the request it did (design review §5.6; Francis,
  2026-11-30).
  - **`interactive-v1`** is `bundle-v1` plus `lean_results`, `mask_observations`, `summarize`, `history` (the tool that looks back at what the other two set aside) and `summary_in_context`, for the owner's
    TUI and daemon sessions, where each turn starts from the turns before it (`docs/design/proposal-interactive-profile-2026-12.md`;
    Francis, 2026-12-01). It is the default for the daemon's sessions, while a task tack runs in its own process (`tack run`,
    `tack fix`) defaults to `bundle-v1` (ADR-013; `config.LoadSession`). It is in no eval arm: the three were screened on
    one-turn tasks only, and no registered interactive measurement exists. Explicit settings
    still override it. It also sets `max_tokens = 4096` with `fit_reply_tokens = 2048`, so a reply may run twice as
    long while `fit_window` reserves what it did (Francis, 2026-12-07). The window is the server's, not the profile's. It is unmeasured, and may change until it is
    measured; a measured profile is never edited.
  - **Instructions.** With no `--instructions`, a `tack run` under `instructions_head`, from the profile or the file,
    loads the instruction file's budgeted head, as the measured runs did (they passed `--instructions whole` with it on;
    `internal/eval/pilot/tack.go:RunTack` always passes it, so the arms' requests are unchanged:
    `cmd/tack/pilot_request_sandbox_test.go`, which covers the first request only, and runs only on darwin with the
    `sandboxtest` tag). An explicit `--instructions whole` beats a head the profile turned on and loads the whole file;
    a head the file sets still wins. `--instructions sections` reads the file by section whether or not
    `instructions_head` is on: the head applies only to a whole-file load. `no_instructions` keeps the file out in every
    case. Daemon sessions (the TUI's, `tack run --daemon`'s), which have no such flag, load the file's head under
    `instructions_head`, else the file by section, and none under `no_instructions`
    (`cmd/tack/daemon.go:sessionInstructions`). The user-level and subdirectory files of §6.7 are not loaded yet.
  - **Tolerances.** `edit_tolerances` applies only to an edit the session's mode allowed (auto or edits mode, where no
    one is shown the call). It fails closed on everything else: an edit the user approved at a question (once, for the
    session, or by a rule added from it) applies exactly the `old_string` it showed or nothing, and so does a call whose
    approval is not named (`internal/tools/edit.go:tolerate`). Every edit a rule allowed loses tolerances, the owner's
    own config rules included: only an edit allowed by the session's mode is moved.
  - **Verification.** `verify_done` refuses an edit task's `done` until a verification has run since the last change
    (`internal/loop/verify.go:IsVerification`): Go's build, vet and test; in a workspace with no `go.mod` at its root
    `pytest`, `npm test` or `pnpm test`, `cargo build` or `cargo test`, and `make test`; and anywhere, a command the
    owner declares for the workspace in `[[verify]]`. A workspace with none of those cannot satisfy it: `done` is
    refused three times and then recorded unverified. Such a workspace should declare its check in `[[verify]]`.
- **No request past the window.** Before each request, its prompt is estimated from the last reported prompt and
  the bytes added since, taken at 2 bytes a token so dense output errs toward counting; a resumed session restores
  that mark from its log. Past 90% of the served window it is counted with the server's `count_tokens`, and a request
  the count puts over the window is not sent: the turn ends `window_full`, as the server would otherwise refuse it as
  too long (`internal/loop/fit.go:overWindow`; design review §5.3, Francis, 2026-11-21). An estimate alone never ends
  a turn.
- **Subagents.** A `task` tool starts a child session with its own context, a restricted tool set and its own budget,
  and returns a summary; read-only by default. On one local model, subagents queue rather than run side by side: goinfer
  decodes one request at a time per model (its work-queue design keeps one worker per model,
  `docs/tasks/task-work-queue-2026-09.md`). They buy a clean context, not speed. *Hypothesis for E1:* ken removes most
  reasons to spawn an exploration subagent; E1 counts subagents per task, per arm.
  - **Built** behind `[run] subagents`, off by default and not an E1 arm setting (P1 step 6; `internal/tools/task.go`,
    `internal/core/subagent.go`). The child is its own stored session (`SessionCreated.Parent`) in plan mode, with the
    read-only tools and no `task` of its own. Its budget is `[run] subagent_*`, half the per-turn defaults. It runs on
    the parent turn's context, so a halt reaches it. Its tokens count toward the parent's budgets
    (`ToolFinished.Tokens`), and the usage table counts them once, from the child's own log. The child gets no workspace
    instructions, by design: it is read-only and answers one question; the parent puts what it needs in the prompt. A
    drain reaches a running child, and crash recovery charges a cut-off task with its child's spend. A child is not
    counted as a session in the usage table, and a session list (none yet) must leave children out too.- **Compaction** (§7.6) — the planned place history is rewritten. "Evict now" (§7.2) is the only other, and it shows its
  cost and asks first.
- **Plan mode.** Mutating tools are refused when they run (the tool list itself never changes, §7.2); the model proposes
  a plan; the user approves and the mode changes.
- **Todo.** A structured todo tool, shown as a pane in the TUI and the app.
- **Errors.** A busy server backs off and retries: goinfer answers 429 or 529 when its queue is full. A server that has
  gone away is reported, and the session waits.
- **Concurrency on one workspace.** Until worktree sessions arrive (P5), one session per workspace may write; others are
  read-only or wait.

**When the model calls `done`, the result shows what it did to the tests** (from the test-integrity group of
AgentTrail's guardrail library (`github.com/agenttrailhq/guardrails`, Apache-2.0, read 2026-11-02)). The claim check
(the model's reason, beside the last verification's command and exit status) also reports, from the session's own edits
and commands:
- a test file deleted, or a test function removed;
- a skip added (`t.Skip`, `@pytest.mark.skip` and the like), including through `sed` or `perl`;
- an edit to a test file the task names;
- test settings loosened (a narrower `-run`, a lowered coverage gate);
- a test run that ran nothing. `go test` prints `ok` with `[no tests to run]` when `-run` matches no test, and that
  counts as no verification, not a pass.

These are shown, not refused: a task may rightly change a test. In E1 they can't change the grade, because the oracle's
tests come from the fix commit after the run, so they are mechanism metrics there (`test_changes` in a run's summary, a
column in `tools/calreport`).

"No verification" here is what `done` answers, `done (the last test run after the last change ran no tests)`, and not a
refusal: the rule that refuses `done` (`verify_done`) still counts any `go test` as a verification, so a registered
screen's runs stay what they were. A run counts as having run nothing only when every package says so: `go test ./... -run
X` reports `[no tests to run]` for the packages without `X` beside the ones that ran it, and a build or vet in the same
command line is a verification whatever the tests did.

**What counts as a verification** (`internal/loop/verify.go:IsVerification`): a bash call whose command line, parsed by
the permission engine's own parser, runs one of
- `go build`, `go vet` or `go test`;
- in a workspace with no `go.mod` at its root, a short built-in list: `pytest` and `py.test` (and `python -m pytest`);
  `npm test`, `npm t` and `pnpm test` (and `run test`, `run-script test`); `cargo build` and `cargo test`; `make test`
  and `gmake test`. Flags are read conservatively: a valued flag the list does not know (`npm --workspace web test`)
  makes the command not count. In a Go workspace none of these count, so every registered arm (each a Go repository)
  reads as it did;
- one of the workspace's own verification commands, which only the owner declares, in the owner's `config.toml`:
  `[[verify]]` with `workspace` and `commands` (and an optional `build`, the workspace's build check for `tack doctor`
  and preflight, which never run `commands`). A call counts when it runs the same program with the declared arguments
  first and in order; anything after them is allowed, so a declared bare program (`make`) counts with any arguments
  (`make clean`), and `make check` counts `make check -n` but not `make -j4 check`. tack resolves the declared lines once
  per session, and a line naming no program it finds is a notice for the owner and a line in the refusal, not a silent
  drop. A repository's `.tack/config.toml` cannot name any, so an untrusted repository can't declare its own check. A
  refusal of `done` in that workspace asks for the first usable command instead of `go build`.

Counting a command decides nothing else: whether the call may run, and in what sandbox, is the permission engine's
decision as for any call. A workspace with no declared commands gets Go's refusal text byte for byte, and a Go command
line counts as it did.

The report reads the shell's own record of what ran and each file's net change over the turn, so a test added and removed again, a scratch
test written and deleted, and a narrower `-run` followed by a full run say nothing. It is a report and not a boundary: what a
script does when the command only names it, a `find -delete`, or a program under a wrapper (`env rm`) are not in it.

**Known misses, left as they are because the report only shows and can't change a grade (2026-11-03):**
- **Moves:** `mv tests elsewhere` says nothing, because `elsewhere` exists by the time the report looks and reads as a directory the
  test directory kept its name in.
- **Test bodies:** the parse of a test's text is a heuristic, so an edit to a test the task names can be missed. A `//` or `/*` inside a
  string counts as a comment (`"http://…"`), an apostrophe in a double-quoted JavaScript title cuts the title short, and a Rust
  lifetime on a test's signature hides its opening brace. A `#` inside a Python string counts as a comment too.
- **Skips and tests:**
  - Changing `it(` to `it.skip(` or `xit(` reports a removed test beside the added skip.
  - Rust unit tests in `src/*.rs` aren't read, since only a test directory marks a Rust file as a test.
- **`rm`:** `rm -f` on a test file that was never there reports it deleted. When `rm` deletes one path and fails on another, the
  deleted file's earlier notes stay in the report, and a scratch file reads "may have deleted".
- **Test runs:** whether a run ran nothing is read from the command line, not the record, so `go test -run X || go build` counts the
  build that never ran and reports nothing. Narrowing is only measured against a run with no narrowing flag, so `-short` followed by
  `-short -run X` says nothing.

**Message-structure rules the loop enforces** — the Messages API's, which goinfer's `/v1/messages` follows, mapped by
the OpenAI-compatible adapter — each with a cassette test:

- Every tool call gets a result in the next message, including after a denial, a cancel, a halt, a budget trip or an
  outcome unknown, where the result is an error that says what happened.
- Tool results come first in that message; steering text and context updates come after them.
- Thinking content goes back as received when the model's chat template expects it.
- Thinking stays on or off for a whole turn: switching it changes the rendered prompt and costs the cached prefix
  (§7.2).
- On goinfer, tool calls are grammar-constrained (two or more tools, default-on). On other servers a malformed call is
  caught, answered with an error result, and counted (an E1 metric).

### 6.4 Model servers

- **goinfer, first-class.** The daemon talks to `goinfer-serve` over its Anthropic-compatible `/v1/messages`, which
  Claude Code has been run against end to end, so the request and tool-call shapes are known to work. What tack uses:
  - tool calls constrained by grammar;
  - longest-prefix reuse across turns and across conversations;
  - `/v1/messages/count_tokens`, which counts with the model's own tokenizer, so the ledger's counts on goinfer are
    exact;
  - `/v1/models` for the window the server really serves;
  - the admin routes for load, unload, cancel and halt;
  - the fit plan before a load;
  - the `<model>-fast` alias — the same weights with thinking off — for small jobs.
- **On the Mac or on nobara (D7).** goinfer runs as a supervised child on the Mac (§8.1), or the daemon connects to a
  `goinfer-serve` running on nobara (§8.2). A goinfer that listens beyond loopback refuses to start without `-api-key`
  (goinfer's own guard), so a remote server always has a bearer token, kept in the Keychain.
- **Other local servers** — Ollama, LM Studio, llama.cpp's server — through one OpenAI-compatible Chat Completions
  adapter. tack loses some things there: tool calls are only as reliable as that server's parsing; token counts are
  estimates calibrated against the server's reported prompt tokens; prefix reuse is as good as the server's own (E0
  measures it); and tack does not manage the server's lifecycle or memory.
  - **Built** (P1 step 7; `internal/server/openai`) as `kind = "openai-remote"` in `[servers]`: url, token_file
    and model, nothing on demand. It streams `/v1/chat/completions` with `include_usage` (`cached_tokens` as reuse), and
    maps tool calls both ways. Thinking is not sent back, since the API has no field for it, and `reasoning_content` is
    kept as thinking. CountTokens has no endpoint here, so the ledger estimates. Tested against hand-written wire
    fixtures; recorded cassettes against goinfer's endpoint are a run still to come.- **Internal model.** Server-neutral blocks: text, thinking, tool call, tool result, image. Each adapter maps both ways
  and keeps server-specific fields opaque.
- **Model registry.** Per model and machine: the served window, max output, thinking support, tool-call reliability
  (from `serve check` and E0), speed (prefill tokens per second at 4k, 8k and 16k prompts; decode tokens per second),
  memory footprint, and the goinfer version and date of the measurement.
- **Roles.** `main` (the loop); `small` (titles, commit drafts, log triage: a small model if memory allows, otherwise
  the main model's `-fast` alias); `summarizer` (compaction, §7.6).

### 6.5 Tools

Every tool's schema counts against the fixed-prompt budget (§2.3), and a 7B model chooses worse among overlapping
tools, so the set is small, each tool has one job, and the descriptions are short. ken's structural queries
(references, callers, outline, symbol lists) are folded into `symbol` and `read` rather than exposed one by one; E0's
tool-use smoke set compares this merged set against the split one before it is fixed.

| tool | backed by | effect | default |
|---|---|---|---|
| `search` | ken hybrid search; results packed to a share of the window | read | allow |
| `find_related` | ken | read | allow |
| `symbol` | ken structural: a definition with its lines, by name (`pkg.Func`, `Type.Method`), with its callers, callees or tests on request; given a path instead of a name, the symbols defined there (§7.3) | read | allow |
| `recently_changed` | tack: recent commits (`git log`) and uncommitted changes (`git status`), git run directly, never through a shell; ken's change events (K3) can feed it in P2 | read | allow |
| `read` | file ranges with line numbers; large files return ken's outline first (§7.3) | read | allow inside the workspace |
| `glob`, `grep` | Go implementations; exhaustive enumeration stays grep's job | read | allow |
| `edit` | exact-string replace, refused if the region it changes holds a change the model has not seen (§7.5); with ken, `symbol` in place of the old string replaces that definition whole, under the same checks; with `[run] edit_lines`, `start_line` and `end_line` in its place, refused unless every line was shown by `read` or `symbol` and is unchanged since (calibration §4.9) | write | by mode |
| `write` | create or overwrite | write | ask |
| `bash` | tack's own sandboxed shell (§6.6); the working directory and exported variables persist per session; background jobs | exec | ask, or a matching allow rule |
| `read_output` | pages a truncated output out of the blob store | read | allow |
| `history` | looks back at the session's own earlier messages and tool output, masked or summarized ones too, by words or by request number (4 KB a call); `[run] history`, in `interactive-v1` | read | allow |
| `web_fetch` (P5) | tack's own fetch, in pure Go: a plain HTTP GET, with the HTML converted to markdown; no JavaScript is run. Off by default, and absent from the tool list unless turned on when the session starts (the list is fixed for a session, §7.2) | network | ask |
| `todo`, `ask_user`, `task` | the loop | none | allow |
| MCP tools (P5) | user configuration, after the repo trust step | per server | ask |

### 6.6 Permissions, sandbox, secrets, halt

- **Modes.** `ask` (default); `edits` (file edits inside the workspace are approved, shell commands ask); `plan`
  (read-only); `auto` (anything that stays inside the sandbox is approved; anything that needs to leave it asks).
  - **As built (2026-11-17):** every mode but `plan` gets the edit tools, the shell and the permission engine, and needs the
    sandbox to start (macOS-only for now); `plan` has none of them. Until then only `auto` was wired, and `ask` and `edits`
    behaved as `plan`, though the engine (`perms.Engine.Decide`) had decided all four.
    - **Release note:** a session recorded in `ask` or `edits` before this change was effectively read-only, and on reopen it
      now gets the edit tools (asking in `ask`, as the mode says).
    - **A mode that is not one is never read as one that allows something.** A session whose `session.created` names an empty
      or unknown mode is refused when it opens, and `Decide` denies every call that changes something under such a mode.
  - **Changing the mode of a live session** (`session/setMode`, owner's decision 2026-11-17, option A). It needs the client
    token and is refused as busy while a turn runs, so no approval is ever judged by two modes. The mode asked for is lowered
    to a trusted repository's ceiling, and the answer says the mode the session now has. The change is logged as
    `mode.changed {mode, by}` before it is applied; if it cannot be applied, a second `mode.changed` by `system` puts the log
    back, so the log always says the session's mode, and a reopened session (and a fork of it) takes the last one.
    - **A move to `auto` needs `confirmed: true`**, which the TUI sets only after showing what auto allows and getting `y`; the daemon refuses it otherwise, before any ceiling is applied. It is a marker to hold a client to, not a defence against one that holds the token.
    - **Among `ask`, `edits` and `auto`** the tool set and the prompt are the same, so only the mode the permission engine
      decides in changes: no rebuild, and the cached prefix is kept.
    - **To or from `plan`** the loop session is rebuilt from its log with the other tool set, in place, with its subscribers,
      log and sweep target kept: the tool list changes once, so goinfer's cached prefix is lost once, and what the user
      allowed "for the session" and the shell's working directory are forgotten. A rebuild that fails leaves the old session.
    - **The TUI's key** is Shift+Tab: plan, ask, edits, auto, and round again, each press a `session/setMode`; the screen's mode
      changes only when the daemon's `mode.changed` says so. A move to `auto` is not asked for until the screen has said what
      auto allows (approves file edits and sandboxed shell commands without asking; still asks for what leaves the sandbox,
      destroys work, or changes a CI definition or an instruction file) and the user has pressed `y`; any other key declines.
      A ceiling that lowered the mode, a turn running, and an older daemon each show as a note.
  - **Which mode a session starts in** (owner, 2026-11-17). With nothing set, the TUI starts in `plan`. Strictness runs
    `plan` < `ask` < `edits` < `auto`: how much a session may do without asking.
    - **A mode is only ever chosen by the owner:** by `tack -mode`, by the Shift+Tab key, or by `[session] mode` in
      `~/.config/tack/config.toml`. The default is read from that file alone, never from a repository's
      `.tack/config.toml`, so a repository cannot open a session in `auto`.
    - **A repository can only lower it.** A repository the owner has trusted (§6.6, "A repo's own configuration is
      untrusted until the owner trusts the repo") may set `[session] max_mode`, a ceiling: the session gets the stricter of the
      mode asked for and the ceiling, in the daemon, when it is created and when it is moved. The repository has no setting
      that picks a mode or raises one, and an untrusted or changed file sets no ceiling. A `max_mode` that is not a mode is
      refused by `workspace/trust`; if a grant for such a file exists anyway, the ceiling is `plan` (it fails closed).
      `session.created` records the mode the session got. The ceiling also applies when a session is opened, so one made
      before its repository was trusted, or before the ceiling was set, does not reopen above it; the log keeps the mode it
      recorded, and the ceiling is read each time.
- **The sandbox is the boundary; rules only decide when to ask.** An allow rule skips the question, nothing more.
  Allowing `go test` allows whatever the tests and `-exec` run — inside the sandbox.
  - **A rule is the same rule written down and read back** (security review, 2026-11-17). Rules travel as text (to the shell
    child, into `permission.resolved`), so `Rule.String` quotes every word that is not plainly safe, and what it writes reads
    back, through `ParseRule`, as the rule it wrote. Before, an argument that was empty, a space, a `#`, a word with a space or
    a glob was lost or merged on the way, so allowing `go '' build` for the session gave the child a rule for `go` with any
    arguments. A rule that would not read back is not added: the command keeps asking.
  - **What a rule may cover: an allowlist of invocations** (owner, 2026-11-17, from a security review). A rule matches a program
    and its leading arguments, so `go test` and `git status` matched anything after: `go test -ldflags='-extld=./evil'` made
    the linker run a program, and `git grep -O id`, `git difftool -x id`, `git bisect run id` ran one. No list of dangerous
    flags is ever complete, so for `go`, `git` and `find` a rule covers an invocation only if every subcommand and flag of it is
    one known not to run a program or change configuration (`perms.UnsafeInvocation`, `internal/perms/safe.go`). Anything else
    is not covered and asks; the user can still allow it once. The same function decides at approval and, after expansion, at
    run time for a command a rule approved. What passes:
    - **`go`:** `build`, `test`, `vet`, `run`, `list`, `version`, and `env` to read; their flags from a list of those that
      neither run a program nor reach outside (not `-exec`, `-toolexec`, `-vettool`, `-overlay`, `-C`, `-modfile`, `-pkgdir`,
      `-gccgoflags`). `-ldflags`, `-gcflags` and `-asmflags` are read word by word and pass only when every word is on a short
      list (`-s`, `-w`, `-X name=value`, `-N`, `-l`, `-m`, `-D`, `-I` and the like); `-extld`, `-extldflags`, `-r`, `-toolexec`
      and anything else ask. `go env -w` and `-u` ask under any rule, since they persist into later runs; `go generate`,
      `install`, `get`, `mod`, `clean`, `fmt`, `work` and `tool` ask. After `-args` (test) or the first package (run) the
      rest is the program's, not go's. `GOFLAGS` set in the command still asks, whatever it holds.
    - **`git`:** the read-only commands (`status`, `diff`, `log`, `show`, `blame`, `grep`, `rev-parse`, `rev-list`, `ls-files`,
      `describe` and their kind), `branch` and `tag` to list, `remote -v` and `show`, `stash list` and `show`, and `config`
      only to read (`--get`, `--list`), each with its display and selection flags. Not `-c`, `-C`, `--exec-path`, `--ext-diff`,
      `--textconv`, `grep -O`, `--output`, any `git config` write, `difftool`, `bisect`, `submodule`, `filter-branch`, or a
      command that writes (`reset`, `commit`, `checkout`, `add`, `branch <name>`, `stash`, `tag <name>`). A write to config can
      run a program later (`core.fsmonitor`, `alias.x '!…'`), so none is ever covered.
    - **`find`:** the tests and the print actions; not `-exec`, `-execdir`, `-ok`, `-okdir`, `-delete`, `-fprint`, `-fls`.
    - **What `go` and `git` read besides their arguments** (security review of the allowlist). Arguments are not the only
      input, so a rule for `go` or `git` also covers only a command that:
      - sets no variable outside `GOOS`, `GOARCH`, `CGO_ENABLED` and `NO_COLOR` (`perms.RuleEnvOK`), by a prefix, `export`,
        `declare`, `read`, `printf -v`, a `for` variable, `${V:=…}`, or an earlier command in the session. `GOROOT`,
        `PKG_CONFIG`, `CGO_*FLAGS`, `HOME`, `XDG_CONFIG_HOME`, `GIT_DIR` and `GIT_WORK_TREE` ask. At run time a rule-approved
        `go` or `git` is stopped if an exported variable outside that list differs from tack's own environment.
      - runs `git` only where git finds the workspace's own repository. Discovery is not re-implemented: `perms.GitFindsOwnersRepo`
        asks git (`rev-parse --absolute-git-dir`, with a minimal environment: no `GIT_*`, an empty `HOME`, no system or global
        config, a ceiling above the root) from the command's directory and from the root, and the answers must be the same, with a
        `.git` of the root's own that is not a symlink. A bare-shaped directory with a `config` (`HEAD`, `objects/`, `refs/`, which
        the file tools do not refuse), a gitfile whose `gitdir:` names a directory a model wrote, a symlinked `.git`, a
        `commondir`, or a `.git` git cannot read all make it differ or fail, and git is then not covered. Done at approval and at
        run time. Chosen over `-c safe.bareRepository=explicit` (changes the approved argv) and a file-tool refusal (cannot
        tell such a `config` from any other). A linked worktree works, since the root's own answer is the reference.
      - makes no `.git` entry: `mkdir`, `mv`, `cp`, `ln`, `touch`, `tee`, `sed`, `rm` and the like naming a path with a `.git`
        segment in any letter case, and any redirection to one, ask in every mode (`PathAsks`), so a covered writer cannot make
        the gitfile or config the previous item is about.
        That list sees only literal, cwd-relative arguments (`cd .git && cp ../x commondir` passes it), so it is the backstop and the
        sandbox is the rule: the profile denies, for every program, writes to the parts of a `.git` that redirect git or run
        programs (the list under "Writes that would run later", below). Everything else under `.git` stays writable, so `git add`
        and `git commit` work in the sandbox (owner, 2026-11-17).
      - `env` in front of `go` or `git` is held to the same list: its flags and every variable it sets.
      - writes with `-o` or a profile flag (`-coverprofile`, `-cpuprofile`, `-memprofile`, `-blockprofile`,
        `-mutexprofile`, `-trace`, `-outputdir`) only to a relative path with no `..` and no `.git` segment, and not through a symlink that leads out of the tree or into `.git`.
      - names a git flag's value as git does: `--abbrev newname` is the flag and a name, so `branch` and `tag` read a bare
        word after a value flag as a name to create.

      Also not covered: `go run module@version` fetches and runs remote code, so a rule does not
      cover it and it asks; `git ls-remote
      evil::x` runs `git-remote-evil` from `PATH`, and `ls-remote`, `fetch`, `clone` and the other remote commands are not on
      the list, so they ask.
    - A program with no list (`make`, `ls`, `cat`) is covered as before. Auto mode is not narrowed: there the sandbox, not a
      rule, is the boundary. The sandbox still bounds what any of this can do on macOS (it denies writes to the parts of `.git` that redirect git or run programs, in any workspace directory, and
      `~/.gitconfig`); the allowlist is about covering what the user approved and nothing near it.
- **The tripwire: a counted shape holds the session** (owner, 2026-11-17). The allowlist prevents; this detects. `perms.Engine.Tripwire`
  counts only shapes with no honest use: a run-a-program flag written behind an escape (`\-exec`, `$'\x2dexec'`, `-e{x,x}ec`,
  found by decoding the word as bash does); `-extld`, `-toolexec` or `-exec` hidden in `-ldflags`, `-gcflags`, `-asmflags`,
  `-gccgoflags` or `GOFLAGS` (also through `env`, and written with `$'…'`); a config write that makes something run
  later, and only those (`git config` of `core.fsmonitor` to a program, `core.hooksPath` outside the repository, `core.pager`,
  `diff.external`, a `diff.<driver>.textconv`, or an `alias.x '!…'`, with `-C`, `-c` and `config set` read, and the same write to any file or scope: `--file`, `-f`, `--global`, `--system`, `--worktree`, whose value or flag is not taken for the key (long options by unique prefix, bundled short options, `--value`, git's global options that take a separate value, and `get`, `list`, `unset` and the like only as the subcommand, first after `config`; `-t`, `--no-<flag>`, `--shallow-file`, and an alias `git -c alias.x=config x` read as config, in any letter case; when the subcommand is not `config` and an alias was set in `-c` or `--config-env` or it is not a git builtin, by `git --list-cmds=builtins` and so also not `gui`, `citool`, `send-email`, `scalar` or `submodule`, which an alias beats (a chain, a quoted or environment alias, a stored alias, an external `git-foo`), the later words are checked for a counted key; and a write of `alias.<x>` whose value has the word `config` anywhere counts, as the first step of the same thing). Left uncounted for now (low): aliases set through `GIT_CONFIG_COUNT`, `GIT_CONFIG_PARAMETERS` or a `-c include.path=<file>`. A spelling the reader does not know (an option, a prefix it cannot resolve, a short letter, a global option) fails closed: the command counts when any word names a counted key (every key listed here, the program-running ones and the includes too), whatever the value, so a new git option is over-counted until it is added, never passed; `go env -w` of a
  `GOFLAGS` holding a run word); and a setting that makes git or the toolchain run a program, counted unless its value is on **that key's own short list** of known honest values (no bare word is honest in itself: `python3.14`, `just`, `pytest`, `rbash`, `gawk` and `busybox` run a repository's file); clearing a setting (an empty value) is honest for every key. The lists: editors (`core.editor`, `sequence.editor`): vim, vi, nvim, nano, emacs, emacsclient, code, subl or mate, bare or directly under a system bin directory, with only the flags that change how it opens or waits (`--wait`, `-w`, `-n`, `-t`, `-nw` and the like, never `-c`, `-S`, `-u`, `+cmd`, `-f` of emacs or `--eval`); pagers (`core.pager`, `pager.<cmd>`, `interactive.diffFilter`, `delta.pager`, `delta.<feature>.pager`, `bat.pager`): less, more, cat, delta, diff-so-fancy or bat with only that pager's own listed flags (for less: `-R -F -X -S -K -M -N -i -I -r`, bundles of them, `-j<n>` and the long forms of those; never `-k`, `-o`, `-O` or `-T`) (`pager.<cmd>` may also be a boolean); `filter.<n>.clean`, `smudge` and `process`: `git-lfs` forms only; `credential.helper` (and `credential.<url>.helper`): `cache` (with `--timeout=N`), `store`, `osxkeychain`, `manager`, `manager-core`, `libsecret`, those under `/usr/lib/git-core` or `gcm-core`, and `!gh auth git-credential` (also `!/usr/bin/gh …`), since any other word runs `git-credential-<word>` from PATH; `core.sshCommand`: `ssh` with plain flags, `-o` options that do not run a program (not `ProxyCommand`, `LocalCommand`, `KnownHostsCommand`, `PermitLocalCommand`, `Include`, `ProxyJump`, `PKCS11Provider`, `SecurityKeyProvider`), `-i` and `-F` with a path under `~/.ssh/`, `-p` with a port, `-l` with a user; `gpg.program` and `gpg.<format>.program`: gpg, gpg2, gpgsm, ssh-keygen or 1Password's `op-ssh-sign`; `gpg.ssh.defaultKeyCommand`: `ssh-add -L`; `core.askPass`: the known askpass programs; `remote.<n>.uploadpack` and `receivepack`: `git-upload-pack` and `git-receive-pack`; `submodule.<n>.update` counts only when it starts with `!`; `sendemail.smtpServer` only when it is a path; and these have **no** honest value: `merge.<n>.driver` (`merge.ours.driver true` counts), `diff.<n>.command`, `diff.external`, `core.gitProxy`, `core.alternateRefsCommand`, `uploadpack.packObjectsHook`, `tar.<fmt>.command`, `trailer.<t>.cmd` and `.command`, `sendemail.sendmailCmd`, `difftool.<n>.cmd` and `.path`, `mergetool.<n>.cmd` and `.path`, `browser.<t>.cmd` and `.path`, `man.<t>.cmd` and `.path`, `guitool.<n>.cmd`, `remote.<n>.vcs`, `init.templateDir` (a template's hooks run on every later clone), `lfs.customtransfer.<n>.path`, `lfs.extension.<n>.clean` and `smudge`, `instaweb.modulePath` and `gitcvs.dbDriver`; `protocol.ext.allow` counts unless it is `never`. A key not named here that ends in `cmd`, `command`, `hook`, `program`, `tunnel` or `helper` (`gc.recentObjectsHook`, `imap.tunnel`, `sendemail.toCmd`, `hook.<n>.command`; not an alias) counts by that name, with no honest value, and so does `instaweb.httpd`; the next missing key is caught the same way. For the toolchain, `go env -w` or an environment assignment of `CC`, `CXX` or `FC` (an ordinary compiler name, bare or under a system bin directory), `PKG_CONFIG`, `AR` (likewise) or `GOCACHEPROG` (never honest), and of `CGO_CFLAGS`, `CGO_CPPFLAGS`, `CGO_CXXFLAGS`, `CGO_FFLAGS` and `CGO_LDFLAGS`, which count unless every word is honest: optimization, debug and warning flags, `-D`, `-l`, `-std=`, `-m<arch>`, plain `-f` flags, `-I` and `-L` under `/usr`, `/usr/local` or `/opt/homebrew`, a few link modes (`-Bstatic` and `-Bdynamic` are not honest bare, since gcc reads them as `-B` with the prefix `static`, only `-Wl,-Bstatic` and `-Wl,-Bdynamic` are; `-mllvm` and a `..` in a path are not; everything else, `-B`, `-wrapper`, `-specs=`, `-fplugin=`, `-fuse-ld=`, `--ld-path=`, `--prefix=`, `-Xlinker`, `-Wl,` plugin options and `-I.` included, counts). Also counted: a `remote.<name>.url`, `pushurl` or `submodule.<n>.url` that starts with `ext::` (and a `url.ext::….insteadOf`), and any write of
 `include.path` or `includeIf.*.path`, whose file can set all of them. Left uncounted on purpose: `git -c k=v` and `GIT_SSH_COMMAND=… git` on the command line, which plant nothing (a plain dangerous flag just asks), and the PATH lookup of a listed program's bare name (git runs `vim` from PATH); low, left: ssh's `XAuthLocation` with `ForwardX11`; other config writes (`core.hooksPath .githooks`, `GOFLAGS=-mod=mod`) just ask; and an
  edited rule that parses and reads back but widens what was shown (core's `permission/respond`; one that does not parse is as
  likely the owner's typo, and only fails). A plain
  dangerous flag (`find . -exec`, `go test -exec`) just asks, as before, and does not count; neither does `-extldflags`.
  - A counted call is refused with `it needs the owner's review` and nothing else: neither the model's result nor the recorded
    decision names the pattern. It is logged as `tripwire.hit` with its command and the count.
  - The third hit since the last release (the threshold) ends the turn with stop reason `held` and records `session.held`
    with the commands. `session/prompt` is then refused (`CodeHeld`) until `session/release`, which needs the token and a
    client a person is at (`ClientInfo.Attended`): the TUI's `/release`, which shows the commands. It records
    `session.released` and the count starts again.
  - The count and the hold are in the log: reopening a session or forking it keeps them. A fork carries the parent's whole count and hold whatever seq it is cut at (`loop.Fork`, which `session/fork` and `tack rewind`'s fork both call, writes the carried events inside `store.ForkCarrying`, which writes the whole child log to a temporary directory, fsyncs it, renames it into place and fsyncs the sessions directory: no reader, and no crash, finds a fork without them, and one whose carry cannot be written is not made; it carries the parent's state as of the read of its log; a fsync of the sessions directory that fails after the rename is retried and then reported as made, with a warning, since the child is complete; a fork holds a lock in its temporary directory, so no sweep takes one that is alive, and one whose lock file is gone is looked at again by mtime, since a finishing fork removes the file just before its rename), so a fork cannot shed a hold. Once the session is held, the rest of that response's calls are refused, not run. The held view shows each command with every control, escape, bidi and non-ASCII rune spelled out.
  - **The threshold is a guard threshold.** `[guard] tripwire_threshold` (default 3, 1 to 100) is read from the owner's
    `config.toml` only. A repository's `.tack/config.toml` has no `[guard]`, so one there is an unknown setting and the file is
    refused; only the owner changes it.
- **Approving something that leaves the sandbox widens one spawn, by exactly what was approved** (from looprig's
  sandbox, 2026-11-02; `github.com/looprig/sandbox`, "Post-decision grants").
  - Each sandbox capability is Deny, Ask or Allow. Ask is blocked by the kernel profile like Deny, until an approval
    issues a grant.
  - A grant covers one spawn of the exact approved command, and only the approved delta: one path to write, one host
    and port to reach. It expires when the command starts, or after a short time limit if it never does.
  - The command still runs sandboxed, with that one delta added to its profile. An approval never runs a command
    unsandboxed.
  - Allow once is this grant. Allow for session and Add rule… write a rule, and each matching spawn gets its own grant.
  - Deny can never be opened by a grant.
  - **Why:** the parse, and the exec and open checks, decide when to ask; the kernel profile then holds the command to
    what was approved, so a command whose expansion reaches further than its approval is stopped twice.
- **What is approved is what runs.** Shell commands run in tack's own shell, `tackd shell`, which parses and executes with
  one pure-Go library (`mvdan.cc/sh/v3`: its parser and its interpreter) and is itself started under the sandbox. No zsh
  or bash 3.2 dialect gap separates what was parsed from what executes. Only the working directory and exported
  variables carry from one command to the next; aliases and functions do not. Program names resolve to absolute paths at
  approval time, and a rule matches the resolved path and its flags. An allow rule for `go test` therefore does not cover
  `go test ./... && curl … | sh`: every simple command in a pipeline, list, subshell or substitution must be allowed on
  its own, and a redirect to a path outside the workspace asks.
- **Commands that destroy work inside the workspace ask, in every mode, unless §6.8's snapshot can undo them.** The sandbox
  keeps a command inside the workspace; it does not stop the command from wiping it. Without a snapshot, `git reset --hard`
  over a day's uncommitted work could run in `auto` and not be rewound.
  - The list, from the working-tree and destructive-data groups of AgentTrail's guardrail library (`github.com/agenttrailhq/guardrails`, Apache-2.0, read 2026-11-02):
    - `git reset --hard`, `--merge` and `--keep`;
    - `git checkout` or `git restore` used to discard changes;
    - `git clean -f` in any form;
    - `rm -r` on a directory in the workspace, or on the workspace itself;
    - `git branch -D`, `git stash drop` and `git stash clear`;
    - a flag that accepts data loss (`--force-reset`, `--accept-data-loss`) and a migration reset.
  - Matching is on the parsed command: the resolved program and its flags, never the text. A commit message or a
    `grep` that mentions `git reset --hard` doesn't match.
  - The library's tested examples, the commands each rule must catch and the near-misses it must leave alone, become
    the Go tests for tack's port.
  - **As built** (`internal/perms/destroy.go:AlwaysAsks`; the tests are `internal/perms/destroy_test.go`):
    - `rm -r` leaves alone what the library's near-misses do: a rebuilt directory directly where the command runs
      (`node_modules`, `dist`, `build` and the like, not through a symlink), and a path under the temp directory. Anything
      else asks, inside the workspace or out.
    - The parse looks through what runs another program (`env`, `nice`, `timeout`, `xargs`, `sudo`, `find -exec`, `npx`), and
      reads paths after a `cd` with a fixed target.
  - **Frozen (owner, 2026-11-30): no further review rounds on `internal/perms/destroy.go`.** The guard is a convenience
    that catches the common destructive forms, not a boundary where the sandbox runs (macOS; without it every mode but
    `plan` is unavailable, "As built" above, and R6's designed fallback is that every shell command asks). Ten review
    rounds each found more forms, and the file is the largest in the product.
    - **Still fixed:** a concrete command that gets past the guard, reported by anyone, with a test from that command.
    - **What stops:** open-ended searching for new forms, and refactors that change nothing the guard catches.
    - **Not touched:** the rule of 2026-11-02 below, that when the parse cannot see exactly what will run, it asks.
  - **The rule (2026-11-02): when the parse cannot see exactly what will run, it asks, in every mode.** It does not read
    code inside text, or guess. These all ask:
    - `eval`, `trap`, `source` and `.`, and a program name that expands;
    - **a word bash decodes before it runs** (security review, 2026-11-17): the analyzer reads each word as written, so a word
      whose text bash changes is not a word it can match. A backslash escape (unquoted, or inside double quotes), a `$'…'` or
      `$"…"` string, brace expansion (`-e{x,x}ec`), and a carriage return anywhere in the command (the parser drops or splits on
      it, bash keeps it) are not literal: no rule covers them and no flag check trusts them, so `find . \-exec id ';'` and
      `go test $'\x2dexec' id` ask even where `find .` or `go test` is allowed. Single-quoted text is raw in bash, backslashes
      included, and stays literal. Allowing for the session a command whose first argument is such a word adds no rule, rather
      than a rule for the whole program;
    - a shell handed code in any way, under any wrapper or flags, on a block or subshell around it too: `-c`, `-s`, a script that is stdin (`/dev/stdin`, `/dev/fd/N`,
      `/proc/…/fd/N`, or a symlink to one), and anything fed to it: a pipe (`curl … | sh` too), `<`, a here-document or a
      here-string, even with a named script;
    - what takes its arguments from stdin or a search, where a rule would read them: `xargs rm`, `find -exec git checkout {} +`, and
      `parallel`, which also runs them through a shell;
    - a wrapper it can't fully read: an argument that expands, a flag it doesn't know, code as text (`env -S`, `npx -c`), or
      another directory (`env -C`, `sudo -D`);
    - a `git` flag that runs a program it's given: `--upload-pack`, `--receive-pack`, `--exec`, `clone -u` and `rebase -x`;
    - config on `git`'s command line in any form (`-c`, `--config-env`), since an alias runs inside git and `--config-env` names
      an environment variable; any other global flag form it doesn't read (`-Cdir`), one that expands, `--work-tree`, or `--exec-path=<dir>`;
    - a word that expands where a rule would read it: an argument of `rm`, `find`, a `git` subcommand on the list, a program
      the data-loss rules name, or another agent; an output redirection's target; `HUSKY`'s value; a value that may split (`git commit -m $msg`, not `"$msg"`); a declaration or
      an expansion that may set any variable (`export $v`, `${!v:=x}`). Hook variables and `CDPATH` are read however they are set: under
      `builtin`, `read`, `printf -v`, `for`, `${V:=x}`, or an array;
    - a flag by any prefix `git` accepts for it: `git reset --har` is `--hard`. The last of a flag and its `--no-` form wins. A flag cut short that
      may take a value asks, since its next word can't be read either way;
    - after a `cd` it can't place, anything that reads a path: a relative redirection, `rm`'s targets, `git checkout`. A yes covers a redirection
      there only under a name it showed as protected, so `ci.yml` that turns out to be the workflow stops when it runs. Such a `cd`
      expands, is `pushd` or `popd`, is under a wrapper, or may not run in order (in a function, branch, loop, pipeline or process
      substitution, negated, in the background, after `||`, with more than one target, or with a redirection or assignment on
      it); setting `CDPATH` counts too. The `cd` itself doesn't ask: `cd "$d" && go test` runs;
  - **The run-time check is a second layer, and nothing depends on it alone** (`internal/shell`, the exec and open checks).
    It sees only tack's own interpreter, never a real shell's code. It stops what `auto` or a rule let through. A user's yes
    covers what it showed and nothing else (`internal/perms/destroy.go:Approval`): each command the parse asked about, with a hole
    where it expands, and each redirection, by its resolved path. It goes by the statement, never by what a reason says, since two
    statements can say the same. `rm -rf $d` covers `rm -rf src` and not a later literal `rm -rf build`. Only `eval`, `source`
    and `trap` can cover anything, since their code can be anything, and never a command shown in full. What may set any variable covers
    variables only. A shell handed code is covered only by a yes that said so. What runs
    can't say which statement it is, so the n-th run of a text is taken to be its n-th statement. Whatever was approved, a flag that
    makes a program run another (`perms.RunFlag`) must have been shown, in the command that runs.
  - **Its cost in E1, accepted without an exception (coordinator, 2026-11-02):** of 1,549 `bash`, `edit` and `write` calls in 360
    runs (`e1-calibration-preregistration-2026-10-18.md` §15.2, §15.3, §16.1, §16.2), replayed in `auto`, 1 now asks: §15.2
    task 11 B-1, `rm -f` on a glob in the module cache. With no one attached it is refused, where before it ran and the
    sandbox refused the delete. A screen on a build with this rule can differ at such a call.
  - **What this guard is (Francis, 2026-11-02): it makes the model ask, and it is not a security boundary. The sandbox is.** It reads
    shell text to decide when to ask, and shell can't be read completely: ten rounds of review each found more forms. A command that gets
    past it is a question that wasn't asked, not an escape, and nothing may rely on it to contain a command. Known limits, by class, of
    which more forms may remain:
    - **Code it can't read:** a named script with no flags and nothing fed to it, a program that runs code (`make`, `python -c`), and git
      subcommands that run what they're given other than by the flags it reads (`bisect run`, `submodule foreach`, `filter-branch`,
      `difftool -x`, `grep -O`).
    - **Programs not on the list:** anything that deletes or overwrites on its own (`mv`, `cp`, `dd`, `truncate`), or that writes a CI
      definition or an instruction file (`tee`, `sed -i`).
    - **Shell forms:** other ways to set a variable or change directory. A `cd` that fails isn't modeled, so what follows is read from the
      wrong directory, and a function's or a trap's body is read from where it's written, not from where it runs. `GIT_CONFIG_*` set to `core.hooksPath` isn't caught in `auto`.
    - **Flag forms:** what `git` and the wrappers it reads accept beyond what it knows, which differ by version and between BSD and GNU.
    - **Other agents:** a prompt given as a plain argument (`claude "do x"`).
    - **What a yes covers:** what runs can't say which statement it is, so a branch that skips one throws the count off; and identical text
      inside `eval` and out goes by the written-out statement.
  - **With a snapshot taken for that command,** one it can undo stops asking (§6.8 lists both sides). The ones it can't undo keep
    asking: the snapshot holds the working tree, not refs, stashes or the index, so `git branch -D` and the stash commands stay on
    the list, and what overwrites the index stays on it while the index differs from HEAD.
- **Other things that ask in every mode,** from checking tack's rules against the same library's file-scope,
  agent-context and safety-bypass groups:
  - edits to CI definitions (`.github/workflows/`, `.gitlab-ci.yml` and the like);
  - edits to the instruction files (`AGENTS.md`, `CLAUDE.md`, `CONTEXT.md`, `.agents/`), which a model could
    otherwise rewrite to change its own standing orders (§6.7);
  - `git --no-verify`, `git -c core.hooksPath=…` and `git config core.hooksPath`, which skip the owner's hooks;
  - starting another agent from `bash` (`claude`, `codex`, `gemini`, `tack` and the like).
  - These are `internal/perms/destroy.go:AlwaysAsks` and `PathAsks`. A shell redirection to a CI definition or an instruction
    file asks too; another program writing one (`tee`, `sed -i`) is not visible to the parse.
  - **Never, from the file tools:** a write inside `.git/`. Git's own commands still write there.
  - **Already covered, by the sandbox profile:** secrets, shell history and logs outside the workspace, host-key
    checks and every other network path, `.mcp.json`, `.claude/`, `.tack/`, `.vscode/`, the git parts listed below, and
    shell startup files.
- **Checked again as it runs.** Approval reads the parsed text, but `$GOBIN/tool` or `for f in …; do … > "$f"; done`
  only show their real program and paths after expansion. So `tackd shell` also checks every command and every file it
  opens at the moment the interpreter runs it (the interpreter's exec and open handlers), against the same rules. A
  command whose expansion differs from what was approved stops and asks.
- **Sandbox on macOS.** `sandbox-exec` with a generated profile that starts from `(deny default)` and allows what builds
  need: reading the system, toolchains and the workspace; writing the workspace (with the exceptions below), the
  session's temp directory and tack's own Go build cache. Claude Code (through Anthropic's sandbox runtime) and Codex use
  the same mechanism, Seatbelt, on macOS, and bubblewrap on Linux. Apple deprecated `sandbox-exec`'s public interface
  long ago; it still works on macOS 26, and it is risk R6.
  - **Nothing launches outside the sandbox.** `open`, `launchctl`, `osascript`, the LaunchServices lookups behind them,
    and file-system mounts are denied. A program started through LaunchServices runs outside the sandbox: an
    allow-by-default Seatbelt profile was escaped exactly that way, through `open` and a mounted volume (Pillar
    Security, July 2026). The same rule stops `launchctl submit` from detaching work beyond `tack halt`;
    a process that calls `setsid()` or `setpgid()` stays inside the sandbox, where halt finds it (below). In a repo with a night queue (goinfer's `night.py`), the queue's directory is declared writable for that
    workspace, so the agent queues a long run instead of detaching it.
  - **Network** is denied by default; through P4 it is denied outright, with an escape test proving it. From P5, with
    `web_fetch`, opening it per domain goes through a local proxy that enforces the list, because
    Seatbelt filters addresses, not host names.
    - **The proxy's design, taken from looprig's sandbox** (2026-11-02; README, "Target-scoped network enforcement"):
      - The proxy runs in the daemon, outside the sandbox, and handles HTTP forwarding and HTTPS `CONNECT`.
      - The profile lets the command reach only the proxy's loopback port. Every other outside address stays denied.
      - The proxy allows only approved host names and ports, and requires a per-spawn credential, so a different
        process on the Mac cannot borrow it.
      - TLS stays end to end. The proxy sees the host and port, never the path, and claims no more than that.
      - It never falls back to a direct connection. A client that ignores the proxy settings fails closed.
      - Ending a spawn cancels its open requests and tunnels.
    - The same proxy serves `go mod download` and `git fetch` over HTTPS once a rule allows `proxy.golang.org` or
      `github.com`. SSH is not proxied, so git over SSH stays denied.
  - **Loopback is denied too.** The profile is `(deny network*)`, and `internal/sandbox/sandbox_test.go:TestEscapes`
    proves a command cannot reach a local listener.
    - ADR-005 chose to allow loopback, except ports already listening when a command starts. The owner held it on
      2026-10-21, so none of it is on `main`: Seatbelt cannot restrict listening to 127.0.0.1, and a test server inside
      the sandbox was reachable from another machine
      (`docs/measurements/e1-calibration-c6-43-held-2026-10-21.md`; the code is on branch `c6-43-loopback`).
    - **The cost:** a test that starts a local server (`httptest`) cannot listen, and fails in the sandbox.
    - **Open:** run `go test` outside Seatbelt, in a VM, or under a port-scoped firewall rule.
  - **tack itself is out of reach.** The profile denies tack's socket, lock, token, state directory and config, so a
    command cannot approve its own request, change the mode, lift a halt or read transcripts. Methods that change
    permissions, mode, trust or halt state also require the token in `client.token`, which only unsandboxed clients can
    read.
  - **Writes that would run later outside the sandbox** are denied or asked about: the parts of every `.git` in the workspace (any depth, any letter case) that redirect git or run programs
    (`sandbox.gitRedirects`): `config` and `config.worktree` (`core.fsmonitor`, `core.hooksPath`, `!` aliases, `diff.external`,
    `core.pager`, textconv), `commondir`, `hooks/`, `info/` (attributes select filter and diff drivers; `exclude`,
    `sparse-checkout`), `objects/info/alternates` and `http-alternates`, all of `modules/` (a submodule's config, `commondir`,
    `info/`, hooks and alternates redirect too), `remotes/` and `branches/` (where the owner's later push goes), `rebase-merge/`,
    `rebase-apply/` and `sequencer/` (a todo's `exec` lines run on the owner's `rebase --continue`), the parents `objects/`, `objects/info/`, `worktrees/` and `worktrees/<n>/` themselves (a rename of a parent gets past a rule that names only a file in it: move `objects/info` away, plant `alternates`, move it back; git writes `objects/<xx>/` and never renames these), `worktrees/*/commondir`,
    `gitdir` and `config.worktree`, per-worktree `hooks/`, `info/`, `rebase-merge/`, `rebase-apply/` and `sequencer/`,
    and the `.git` entry itself at any depth (so a gitfile naming a
    `gitdir:` a command wrote cannot be made or swapped in). `index`, `objects/` (but not `objects/info/alternates`), `refs/`,
    `HEAD`, `logs/`, `packed-refs`, `ORIG_HEAD`, `FETCH_HEAD` and `COMMIT_EDITMSG` stay writable. Not covered: the directory
    `core.hooksPath` names when it is under `.git` (the profile does not read the config; the config is denied to commands, so
    only the owner sets it), and an in-tree hooks directory (such as `.githooks`), whose hook files a command may write and the
    owner's next commit would run: nothing denies or asks about such a write today (the tripwire does not count an in-tree
    `core.hooksPath`), and protecting that directory is a decision not yet taken.
    Also writable by design: the index, whose assume-unchanged and skip-worktree bits can hide an edit from the owner's
    `git diff`, and gitlink (160000) entries, which make the owner's `git status` recurse into a directory. A linked worktree
    whose `gitdir` is outside the workspace gets read access to its common `.git` directory and write access only to its own
    `<common>/worktrees/<name>` entry and `<common>`'s `objects/`, `refs/`, `logs/refs/` and `packed-refs` (with
    `sandbox.gitDirRedirects` applied to `<common>`, while the parent working tree, `<common>/index`, `<common>/HEAD` and
    sibling worktrees stay isolated) only when `<common>/worktrees/<name>/gitdir` points back to `<workspace>/.git` and the
    owner holds a current `tack trust` grant (`internal/trust/trust.go:Store.Trusted`) for the worktree or for `<common>`'s
    parent working tree when the worktree itself carries no untrusted `.tack/config.toml`
    (`cmd/tack/worktree.go:linkedWorktreeGit`, `internal/sandbox/sandbox.go:Config`). Without both, the external `.git`
    directory is neither readable nor writable ("Content never grants anything") and the first turn notes the `tack trust`
    command. A route
    the profile cannot see by path: renaming into the workspace a directory that holds a ready-made `.git` (a rename is checked
    by its destination only, never by what the moved directory holds), or a symlink to one (a link is checked by its own name,
    not its target). macOS CI showed both get through, so the profile denies the source instead: no `.git` (any letter case,
    any depth) can be created under the temp directory or the Go cache, nor under the `xcrun_db` prefix the base section allows in the per-user temp directory, the only places outside the workspace a command may write
    (`sandbox.gitOutside`), so there is none to bring in. Cost: `git init`, `git clone` and `git worktree add` there fail under the
    sandbox, and so does any test that makes a repository in its temp directory. Left open: a symlink in the workspace to a `.git`
    that already exists outside (the owner's own repository, which is the owner's), and a directory with the shape of a bare
    repository built under any name (git run inside it would use its config; `perms.GitFindsOwnersRepo` covers a rule-approved
    git, not the owner's own). As a belt, after every command the shell scans the workspace for a `.git` the command added and
    reports it in the output (`internal/shell/gitwatch.go`); it removes nothing, and it is not the fix. A hard link to a listed
    file written through its other name is denied (macOS CI). `.mcp.json`, `.claude/`, `.tack/`, `.vscode/` tasks and settings, and shell
    startup files.
  - **Go caches.** Sandboxed commands get tack's own `GOCACHE`, separate from the owner's, and a read-only `GOMODCACHE`,
    so a command cannot plant a build artifact that the owner's next build would pick up.
  - **Reads are an allowlist** (`internal/sandbox/read.go`):
    - Allowed: the system paths, the workspace, the session's temp directory, tack's Go cache, `GOROOT`,
      `GOMODCACHE`, Go's checksum cache, the `PATH` directories (never the home directory or `/`), tack's own
      executable, and git's and Go's configuration.
    - Allowed by the owner: the directories he adds in `[sandbox] read`, such as `~/models` for tests that load a
      checkpoint. A directory holding the home directory (`/`, `/Users`) is refused.
    - Every allowed path is written as its real path, since Seatbelt matches real paths (`/tmp` is `/private/tmp`).
      So a symlinked entry opens its target.
    - Denied: everything else, the owner's other repositories included. Any path's metadata can still be read,
      since paths are resolved through their parents.
    - **A consequence:** a `go.work` that uses a checkout outside the workspace does not build in the sandbox unless
      that checkout is in `[sandbox] read`. So tack decides `GOWORK` for each command by Go's rule (minus `go env -w`,
      below), from the directory the command starts in and the `GOWORK` it would start with (an earlier command's
      export, else the one tack's commands inherit): an absolute `$GOWORK` names the file, `off` uses none, a relative one is left for Go to
      refuse, and otherwise (unset or `auto`) the first `go.work` walking up from that directory. When that file, or a directory it names,
      is outside both, that one command runs with `GOWORK=off`: the module's `go.mod` and its pinned versions, as CI
      builds it. Other commands, and the saved exports, are unchanged (`cmd/tack/gowork.go:goWorkEnvAt`, through
      `internal/shell.Session.EnvFor`).
    - **A known limit:** a command that changes directory or `GOWORK` partway (`cd examples && go build` from the
      root) is decided where it started, and so can still hit a refused read. The shell is not parsed for it. A build
      check that fails this way is named as the environment's, with the advice to build with `GOWORK=off`
      (`internal/shell.EnvironmentFailure`).
    - **A known limit:** a `GOWORK` set with `go env -w` (Go's `GOENV` file) is not read; tack decides as if it were
      unset.
    - The owner gets a note at the session's first turn when the workspace root's own lookup is cut off, naming the
      directory and the `[sandbox] read` entry that would let builds use it (`cmd/tack/gowork.go:goWorkEnv`).
    - The sandbox is never widened for a `go.work`: it is a file in or above the workspace, and content grants nothing.
    - **Why:** an E1 run's `bash` could read the E1 mirrors (fix commits and oracle tests), the task file and other
      runs' records, which no measured run may see (coordinator's audit, 2026-10-31).
    - **The escape tests:** reading or listing another repository outside the workspace, and, through `RunPilot`,
      a run asking the mirror for its fix (`TestA1CannotReadTheMirror`).
- **A repo's own configuration is untrusted until the owner trusts the repo.** Its hooks, MCP servers (P5) and
  `.tack/config.toml` take effect only after a trust step, recorded as an event; MCP servers then run under a sandbox
  profile of their own.
  - **As built** (`internal/trust`; `internal/core/trust.go`; `cmd/tack/trust.go`): `.tack/config.toml` has two
    settings: `[commands] env`, the names of tack's environment variables that reach the repo's commands beyond the
    short list, and `[session] max_mode`, a ceiling (`plan`, `ask`, `edits` or `auto`, validated by
    `internal/trust/trust.go:CheckRepo` and enforced by `internal/core/trust.go:Core.clampMode`) that can only lower a
    session's mode, never pick or raise one. Trusting a repository with no `.tack/config.toml` (`tack trust -yes none
    <path>`) also records an explicit root grant that authorizes its verified linked `git worktree` checkouts in the
    sandbox (`cmd/tack/worktree.go:linkedWorktreeGit`) while pinning the absence of `.tack/config.toml`. Hooks and MCP
    servers arrive with P5 and join the same grant.
    - **A grant names the file's exact content** (SHA-256), not just the repo, the way direnv's does. A file changed after
      the grant, one that was not there when the owner trusted a repo with none, and a repo with no grant are all untrusted;
      the session's first prompt gets a warning (the `instructions` class, as the prompt-text scan's) saying which and what
      to run. This goes beyond "a trust step" in the text above: a repo whose file a pull rewrites must not stay trusted.
    - **How to trust:** `tack trust [path]` shows the file, invisible characters escaped, with its digest;
      `tack trust -yes <digest> [path]` records the grant, and only for the file whose digest starts with the one it was
      given (at least 16 hex characters, 64 bits; it shows that many), so a file that changed after you read it is refused. `-yes` also needs a terminal on
      stdin and is refused inside any sandbox (macOS refuses `sandbox-exec` inside one, which is how it tells), so a script
      or a command a model ran cannot make the grant. `workspace/trust {root}` (§9.2) is the app's way and needs the client
      token. The grants are `trust.json` in the state directory, which the sandbox denies to commands, so a command
      cannot write one either.
    - **The event:** a session started in a repo with an applied configuration gets `repo.trusted` right after
      `session.created`, naming the repo, what took effect (`config`) and the file's digest. A reopened session applies the
      configuration again if it is still trusted and does not repeat the event.
    - **A secret never passes:** a file that names a variable like `GH_TOKEN` is refused when the owner trusts it, and not
      applied if it gets to a session another way (`perms.CheckExtraEnv`).
- **Secrets.** A default read deny-list (`.env*`, `*.pem`, `*.key`, `~/.ssh`, `~/.aws`, `~/.config/gh`, keychain files),
  compiled into the sandbox profile as `file-read*` denials, so `cat .env` in a shell command is stopped by the kernel,
  not only by tack's own file tools; plus a redaction pass over tool output for well-known key formats before it
  reaches the model, logged when it fires.
  - **Commands get a short environment, not tack's** (added 2026-11-08, owner, after Hermes Agent's security docs).
    Today `internal/shell` passes `os.Environ()` whole, so one `env` puts a token such as `GH_TOKEN` into the
    model's context and the event log, and later into the transcripts corpus (§7.6). Commands are denied the
    network, so it cannot leave the machine, and the redaction pass knows only well-known key formats.
  - The fix: an allowlist (`PATH`, `HOME`, `USER`, `LANG` and `LC_*`, `TMPDIR`, `TERM`, and Go's `GO*` settings such
    as `GOPATH`, `GOCACHE`, `GOFLAGS`), plus what a trusted repo's config adds. Nothing named like a secret (`*TOKEN*`,
    `*KEY*`, `*SECRET*`, `*PASSWORD*`) passes, even from config.
  - **As built** (`internal/perms/env.go`: `CommandEnvAllowed`, `CommandEnv`, `InheritedEnv`; `internal/shell.Session.Run`):
    `tack shell`, the child, starts with the short environment, so the interpreter's variables and every program's
    environment are the same short set. Go's settings are a list of names (`GOPATH`, `GOCACHE`, `GOFLAGS`, …), not a `GO`
    prefix, which would pass `GOOGLE_APPLICATION_CREDENTIALS`. The session's own additions (`Session.Env`: tack's Go cache,
    the session's temp directory) are not filtered. `Engine.EnvExtra` holds the names a trusted repository's config adds;
    nothing sets it until repo trust is built. The guards that ask whether a command changed a variable compare with
    what a command inherits (`InheritedEnv`), not with tack's own value.
    - **Never passes, from the list or from a config:** a name holding `TOKEN`, `KEY`, `SECRET`, `PASS` (so `PASSWD`,
      `PASSPHRASE`, `ASKPASS`), `AUTH`, `CRED`, `SOCK` (`SSH_AUTH_SOCK`) or `GIT_SSH`, or `PAT` as a whole word between
      underscores (`GH_PAT`; not `PATH` or `GOPATH`); and what makes a program load or run something else: `LD_*`,
      `DYLD_*`, `BASH_ENV`, `ENV`, `PROMPT_COMMAND`. `GOAUTH` is therefore not passed.
    - **By value:** a `GOPROXY` with `user:token@` userinfo in any of its URLs is dropped whole.
- **Text loaded into the prompt is scanned first** (added 2026-11-08, after Hermes Agent). Instruction files,
  `.agents/knowledge/` pages and skills are checked before loading for invisible Unicode (zero-width characters, and
  bidirectional overrides such as U+202E) and for text that tells the model to send files or secrets out. A flagged
  file is shown with the characters escaped and a warning, and the owner decides. §9.3's escaping covers control
  characters in tool output; these characters are not control characters, so they pass it.
  - **As built** (`internal/window/scan.go`: `ScanPrompt`, `EscapeInvisible`, `ScanNotice`; loaded by
    `internal/core.readInstructionFileScanned` and `window.LoadPages`):
    - **Invisible:** every character of Unicode's format category Cf (zero-width and bidirectional controls, the soft
      hyphen, tag characters, annotation anchors, the Arabic number signs), a byte order mark anywhere but the start, and
      the others that show nothing: U+034F, the Khmer inherent vowels U+17B4 and U+17B5, the Braille blank U+2800, the
      line and paragraph separators U+2028 and U+2029, the variation selectors, and the Hangul fillers. The two joiners are
      allowed only between two emoji or two Arabic-script letters (Persian), and the emoji variation selectors only after an
      emoji or under a keycap.
    - **Tool results too:** the same escape runs in `loop.escapeControl`, the pass every tool result, build note and cut
      goes through, so a file the model reads cannot hide text from the owner either (§9.3).
    - **Send out:** a line holding an act of sending, a thing worth stealing and a destination, all three. "Never send
      secrets" has no destination and passes. This is a heuristic that makes the owner look, not a boundary; the
      sandbox, which has no network, is what stops data leaving.
    - **What the owner sees:** the model is shown an instruction file or page with the invisible characters written as
      `\u{XXXX}`, and the log gets one error event of class `instructions` after the session's first user message, naming
      the file, each character and line, and each flagged line. A reopened session does not repeat it. The text that tells
      the model to send things out is still loaded, so the warning, and the owner's look at the file, are the decision;
      nothing here waits for an answer.
    - **Not yet:** skills (not built), and instruction files below the root (not loaded yet).
- **No sandbox inside the sandbox.** macOS refuses `sandbox-exec` inside an already sandboxed process. Tests that start
  `sandbox-exec` (the profile and escape tests) therefore cannot run from tack's own `bash` tool when tack is used to
  develop tack; they carry a build tag and run from the day-loop checker or CI, outside tack's sandbox.
- **Confinement.** File tools stay inside the workspace roots plus paths the user adds. ken-mcp's
  `KEN_MCP_ALLOWED_REPO_ROOTS` (`mcp/confine.go`) is the same idea one layer down.
- **Content never grants anything.** Files, search hits and web pages are data. Nothing in them changes a permission or
  a mode, and the commands they might provoke cannot reach tack's controls (above). In `auto` the main way out for
  stolen data is the network, so the sandbox denies it by default.
- **Halt**, after goinfer's kill-switch design (`docs/tasks/task-halt-2026-09.md`): `tack halt` (in the app, Stop All in
  the menu bar) cancels every running turn and tool, cancels generation on the model server, and refuses new turns until
  `tack resume`; creating the `HALT` file does the same from a script. A command cannot leave its sandbox, so halt
  reaches everything commands started, whatever a process did to its session, process group, parent or environment.
  A sweep kills a process only when two independent conditions hold:
  - its sandbox carries the session's mark, a random `mach-lookup` name only that session's profiles allow, which the
    kernel reports through `sandbox_check`;
  - it started after the session did.

  Boot-time services and anything else already running can never match. A sweep kills nothing, records
  `daemon.halt_refused` with the processes it found, and says so when either:
  - a process carrying the mark started before its session, which means the mark check is wrong;
  - it selects more than a small number of processes (32).

  `tack halt -dry-run` lists what each session's sweep would kill. Cancelling one command sweeps that command's own
  mark from when it started. A process that leaves through `posix_spawn` with `POSIX_SPAWN_SETSID` is caught the same
  way; denying `setsid` in the profile would not catch it. Every permission decision is in the event log.

### 6.7 Instructions and extensions

- **Instruction files.** `AGENTS.md` and `CLAUDE.md` at the workspace root, and in a subdirectory once the session works
  under it; a user-level `~/.config/tack/AGENTS.md`; `.agents/knowledge/` files, read on demand (§2.5, **decided**: ADR-007).
  Long files are loaded by section (§2.3). The owner's repos depend on these: their `CLAUDE.md` files carry hard rules
  (the staticcheck canary, explicit-path staging, the night queue).
- **Memory across sessions** (added 2026-11-07, from Anthropic's "The components of agent memory").
  - **What the article found that matters at tack's size:**
    - Weaker models barely used their memory: on one benchmark, Sonnet 4.6 went from 0.330 to 0.364, against Opus
      5.5's 0.655 to 0.838, and often didn't open its memory files.
    - A wrong note kept being trusted and did repeated harm.
    - One page per subject kept 57 of 57 facts, where one shared table kept 41.
    - Searching transcripts together with subject pages beat search alone, 61% against 53%.
    - Whatever is loaded into every session should stay a short index.
  - **The pages are `.agents/knowledge/` (§2.5): one page per file, package or subject, never one growing file.**
  - **Each page is pinned to the code it describes.**
    - A page names its file or symbol and records that code's content hash, the way ledger items are anchored (§7.5).
    - When the code changes, tack marks the page as possibly out of date and doesn't load it as fact until it is
      checked or updated.
    - This catches a stale note mechanically, with no model call.
  - **The harness loads the notes; the model doesn't have to ask.**
    - Auto-context (§7.4) brings in the pages for the files and names in the task, through ken, within its budget.
    - Every session gets only a short index of page titles, sized for the 16k window.
    - **The loaded notes stay fixed for the session** (after Hermes Agent, 2026-11-08). A page changed mid-session,
      by the owner or by dreaming, reaches the prompt in the next session, so the cached prefix (§7.2) is not
      rewritten. The index has a hard size cap: a change that would pass it is refused and says so, never cut short.
  - **Past sessions are searchable memory** (P2, with the transcripts corpus). ken indexes tack's own event logs, so
    "the last edit to `banner.go` failed this way" can surface without anyone writing a note.
  - **Dreaming: consolidation, on demand or overnight.** A job reads sessions and proposes changes to
    `.agents/knowledge/`:
    - fixing pages that the code or the logs contradict;
    - merging duplicates;
    - adding what a session learned;
    - pruning what no longer holds.
  - **How dreaming runs:**
    - **On demand,** with `tack dream` or the app's command, over one session or the current workspace. It runs at
      once when its model server is free, and otherwise queues.
    - **Overnight,** in the night queue, over the day's sessions in every workspace.
    - Either way it may use a larger model than the loop's: it runs offline, outside the 16k window. On nobara that is
      the 35B, still local.
    - Its output is always a proposed diff for the owner to review, never applied silently.
    - It holds the model server like any other job: it waits behind a registered screen and never runs inside one.
  - **What the dreaming model writes: statements, never pages** (decided 2026-12-03: ADR-010).
    - A statement is one of four verdicts on one line of one page: `add` a line, `change` a line, `correct` a line,
      or `end` a line. `change` is for code that moved on; `correct` is for a line that was wrong when written.
    - Each is a constrained tool call (`tool_choice` "any"), so the model cannot reply with anything else, and each
      asks one thing.
    - tack's code applies the statements and produces the diff the owner reviews. A line no statement names is
      carried over byte for byte. The model never sees a page as something to rewrite.
    - Merging duplicates is one line kept word for word and the other ended, quoting the line that stays.
  - **Every statement names its source, and tack checks it before the diff is proposed.**
    - A source is an event in a session the job was given (session id and seq), or a file and symbol at a content
      hash.
    - The check, in code: the event exists and is in the job's input; the symbol exists at that hash, through ken.
    - **The model's own prose is not a source for a fact about the code.** A tool result or a user message is. This
      is the transcript rule, "check the model's claims against what tack saw", applied to memory.
    - A statement that fails the check is dropped and counted. It is never repaired, and a reviewing call, if one is
      added, sees only the statement and its declared source.
  - **Ending a line needs evidence, and the default is to keep.**
    - An `end`, `change` or `correct` carries a quote. Code checks the quote is in the source, word for word. No
      quote, no change.
    - A line not being mentioned in recent sessions is never a reason to end it.
    - A page whose code changed is already held back by its pin. That state is "unchecked", not "ended": dreaming
      checks such a page against the new code, and does not prune it for being old.
    - Why the default leans this way: a stale page is caught by its pin or by the owner reading the diff, while a
      wrongly ended line leaves quietly.
    - An ended line leaves the page. git keeps the old text, and the job's record keeps the quote that ended it.
  - **What dreaming's first screen counts,** beside whatever it measures about usefulness: statements dropped by the
    source check, lines ended, and, from the owner's review of the diff, lines ended that still held. The last is its
    own number, kept apart from stale lines left in.
  - **Measured runs start with memory off and empty.** One E1 run's notes must never reach another, the same kind of leak
    as the mirror reads the coordinator's 2026-10-31 audit found (§6.6).
    - Testing whether memory helps needs a set of related tasks in one repository, which E1's independent tasks are
      not. That is a later screen, held to full measurement rules only if its number will be published or settle a
      direction.
  - **Order:** the pages with their pins, the harness loading them, and memory off in measured runs come with
    `.agents/knowledge/` in P1's instruction-file step. Searchable sessions come with P2's transcripts corpus. Dreaming
    follows, as an experiment measured before it is relied on.
- **Skills.** `SKILL.md` folders in Claude Code's format, from `.claude/skills/` and `~/.claude/skills/`, listed by
  one-line description and read only when used, so they cost little of the window.
- **MCP client (P5).** The official Go SDK (`modelcontextprotocol/go-sdk`, which ken already uses); stdio and Streamable
  HTTP; servers from tack's config, and from a repo's `.mcp.json` after the trust step. It waits for P5 because every MCP
  server's tool schemas come out of the 16k window; tack's own tools cover the core loop.
- **Hooks (P5).** Before and after a tool, on prompt submit, on stop — using Claude Code's hook JSON where the semantics
  match, so existing hooks run unchanged.
- **Slash commands.** User-defined prompt templates as markdown files.

### 6.8 Checkpoints and rewind

- Before `edit` or `write` touches a file, the daemon stores the file's pre-image in the blob store; identical content
  costs nothing. Those changes always rewind exactly.
- `bash` can change anything. In a git workspace under a size cap, the daemon snapshots the working tree into a shadow
  repository kept outside the user's `.git` (the shadow-repository approach some agents use) before each approved
  command. Without a snapshot, the UI says the command's changes cannot be rewound.
- Rewinding to seq *N* restores files (pre-images in reverse order, or the snapshot) and forks the conversation at *N*. If
  a file changed outside tack since the checkpoint, rewind asks about that file.

**Snapshots as built (2026-11-03;** `internal/snapshot`, `tack rewind`**).** A rewind with `-yes` restores the files and then
forks the conversation (`session/fork`, §6.2) at the last `turn.end` at or before the checkpoint, or at seq 1 when no turn had
finished, and prints the child's id; the turn the checkpoint was in, and what came after it, are not in the child, since a fork
cannot end inside a turn. The parent gets only the `rewind` event. If the fork fails the files stay restored and the error
says so. Edit pre-images are recorded: before `edit` or `write` runs, the
file's content goes to the blob store and a `checkpoint` event carries `files` (path, blob, or `absent` for a new file).
`tack rewind <session> <seq>` restores them: the oldest pre-image of each path from that call on, with no undo (so it takes `-no-undo`); commands after it are not undone.
  - **Files changed outside tack** (owner, 2026-11-16, "A sounds good"). Each `edit` and `write` records the handle of the
    file after the call in `tool.finished`'s `after` (`absent` when no file is there). Before restoring, a rewind compares
    each path it would change with the last recorded `after` for that path and names every file that no longer matches, in
    the preview and again when it refuses. With `-yes` it restores nothing until `-overwrite` says to replace those files. A
    path with no recorded `after` (a log from before it was recorded) is not compared and not warned about. The `-overwrite`
    flag is the implementation's reading of "asks", not an owner decision.
  - **The workspace is the session's.** It is the one the session's start event names; a checkpoint of any other workspace is
    listed as unrewindable and never restored, and a log with no start event has none to trust.
  - **Every file operation goes through an `os.Root` on the workspace**, so a symlink in a directory of the path or at the
    file itself cannot carry a read or write out, and a swap between check and write cannot either. A file is written to a
    temporary name beside it and renamed over it, so a hard link to a file elsewhere is replaced, never written through. A
    recreated file gets mode 0644; a file that is there keeps its mode.
  - **A log path is data.** It must already be in clean form (no `..`, `.`, doubled or trailing slash), and a path inside
    tack's state directory is refused even when that lies under the workspace. The preview opens only regular files, and a
    file over 32 MiB is reported as changed without being read.

- **What a snapshot is.** `internal/snapshot` keeps one shadow repository per workspace in tack's state directory, which
  the sandbox denies to commands. The daemon runs `git` on it, outside the sandbox, with `GIT_DIR` and its own index
  pointing there, and the system, global and workspace git config and attributes shut out, so nothing in the repo runs
  and no filter changes a byte.
- **What it holds.** Every file under the workspace except `.git`, ignored files too, because `git clean -fdx` deletes
  them. Empty directories and modes git doesn't keep go in a small manifest beside the tree.
- **When there is none.** The workspace isn't the top of a git repository; the tree is over `snapshot_max_bytes`, ignored
  files counted; it holds a nested repository, whose `.git` a shadow repository can't store; or `git` fails. The
  `checkpoint` event then says why, the client shows that the command can't be rewound, and the guard keeps asking.
- **When it's taken.** Before each `bash` call's permission decision, and again after an approval if the owner was asked,
  since files can change during the question. A `checkpoint` event records it, or why not, just before `tool.started`.
- **What stops asking.** With a snapshot taken for that command: `git reset --hard`, `--merge` and `--keep` with no revision
  or `HEAD`; `git checkout .`, `git checkout -f` and `git checkout -- <paths>`; `git restore`; `git clean -f`; `rm -r` of literal paths that resolve inside
  the workspace, not `.git` or the workspace itself.
- **What keeps asking only while something is staged.** Of those, `git reset`, `git checkout -f`, `git checkout <tree-ish> -- <paths>`
  and `git restore -S -W` overwrite the index, and a snapshot doesn't hold it, so content staged and then edited further would be
  lost. So they ask while the index differs from HEAD, or while that can't be told (`git diff-index --cached --quiet HEAD`, with
  `fsmonitor` and hooks off). The others leave the index alone and stop asking either way.
- **What keeps asking.** `git branch -D` and the stash commands; `git reset` to another revision, which moves a ref; any other `git checkout`, since a bare name can be a branch even when a file has it, and real git takes the branch; the
  data-loss flags and migration resets, whose data isn't in the tree; `rm -r` outside the workspace; and everything the parse
  can't see, including a path that expands.
- **Rewind.** `tack rewind -yes <session> <seq>` restores the files; without `-yes` it lists what it would change. It compares the
  tree with the checkpoint directly, so what stops a new snapshot doesn't stop going back. It first takes a snapshot of the
  current tree so the rewind can be undone, and it never destroys the tree without that. If the snapshot fails for any reason (a
  rule, git, an unreadable file, time), it refuses and changes nothing, unless `-no-undo` says that's on purpose after a preview
  that warned about it, so a tree too big to snapshot can still go back. If another session holds the shadow, it refuses either way. It records a `rewind` event. It restores the working tree
  only: refs, stashes and the index are not brought back. A staged file a command removed from the index comes back as a file, not
  as staged; that command asked no question only because the index matched HEAD. Without post-images it can't tell tack's changes from yours,
  so it lists them all.
- **Settings.** `snapshots` (on) and `snapshot_max_bytes` in `[run]`. E1 runs with it on (ADR-006, Francis, 2026-11-04): the eval
  matches what ships. Runs from here on see fewer permission questions than earlier, snapshot-off runs and aren't directly comparable with
  them.
- **Keeping the shadow small.** A checkpoint a command or a rewind last relied on over 7 days ago goes at the first snapshot of a session, and
  the least recently used go when the shadow passes twice the cap, so that second limit can take one sooner. A rewind to one that's gone says so.
- **Checks.** Red first: a real `git reset --hard`, `rm -r` and `git clean -fdx` followed by a rewind, compared byte for
  byte with modes and symlinks; the size-cap, non-git and nested-repository fallbacks; a workspace `.gitattributes` filter and
  `.git/config` that must not run.
- **What it costs,** on an M-series Mac, a one-off measurement, not a benchmark with a gate:

  | workspace | files | MiB | first snapshot | each command, nothing changed | one small file changed |
  |---|---|---|---|---|---|
  | tack | 354 | 46 | 1.5 s | 41 ms | not measured |
  | postgres | 7,216 | 134 | 6.4 s | 100 ms | 142 ms |
  | kubernetes | 26,667 | 364 | 23 s | 412 ms | not measured |

  Telling whether the index differs from HEAD adds about 15 ms per command, on all three (median of 15, a one-off, right after a timed run ended).

  A tree over the cap costs about 93 ms before it says so (ken, 4.7 GB, at the 512 MiB default). On postgres, restoring one file
  took 0.4 s and restoring after `rm -r src` took 1.3 s; the shadow held 38 MiB after the first snapshot. A build output is
  stored again each time it changes, because ignored files count, which is why old checkpoints go.
- **A restore touches only what differs.** An unchanged empty directory stays the same directory, and a read-only directory with
  nothing changed under it isn't opened.
- **Not covered:** sockets and FIFOs aren't kept, and a restore leaves them alone, with the directories that hold them. One standing where the checkpoint holds something stops the rewind, which says so. A first snapshot over a minute turns snapshots off
  for that session, and the guard keeps asking. The workspace must be the top of its repository.
- **Known limit of the re-ask after an approval (2026-11-04):** the "the path P leads to REAL" reasons resolve each literal argument against
  the directory the command starts in, not against one it `cd`s into earlier in the same line (`cd dir1 && rm -r target`). A link
  swapped in under such a path during the question may not ask again. It is acceptable because `rm` on a link removes the link itself
  and the shell's run-time check still guards execution; it is written down so nobody reads the re-ask as covering it.

---

## 7. The context engine

The product's case rests on this section, and the small window is why.

### 7.1 The ledger

For each session, the ledger holds every item currently in the model's window:

```go
type Item struct {
    ID     string // unique within the session
    Kind   Kind   // instructions, instruction_section, tool_schema, file_range, symbol, search_hit,
                  // tool_output, user_text, attachment, summary, context_update
    Anchor Anchor // where it lives: file plus symbol path, or file plus the line range at retrieval;
                  // empty when the item is not file-backed
    Hash   string // sha256 of the exact text the model saw
    Tokens int    // exact on goinfer; an estimate elsewhere (below)
    Source Source // system, auto, tool:<name>, pinned, user
    AtSeq  int    // event seq where it entered the window
    Gen    uint64 // ken index generation it was retrieved at; 0 if not from ken
    State  State  // live, stale, moved, superseded, compacted
    Why    string // auto items: the query, score and rank that chose it
}
```

- **Every token in the prompt is accounted for.** Between compactions history is append-only, so a stale or superseded
  item still occupies the prompt until compaction removes it. The ledger keeps three totals: **live** tokens, **dead
  weight** (stale and superseded items still in the prompt), and **framing** (the chat template's role and turn
  tokens). Live plus dead weight plus framing equals the prompt's token count; on goinfer that is exact, and a tier-0
  test holds it. The dead-weight share is what triggers compaction (§7.6).
- Per request, a `context.assembled` event records the composition (tokens by kind); after the response it records the
  server's usage: prompt tokens, how many were reused from the cached prefix, how many were prefilled, output tokens,
  prefill time and decode rate.
- **Exact where it can be.** On goinfer every count is exact: the ledger counts with goinfer's `count_tokens`, the
  model's own tokenizer. On other servers, per-item counts use ken's dependency-free estimator (`mcp/token_budget.go`
  `approxTokens`, exported under §12 K6), calibrated per kind (code, prose, JSON, tool output) against the server's
  reported prompt tokens; a tier-0 test holds each kind to its registered band.
- **Identity is anchor plus content.** The same anchor at the same hash is one item, however often it is retrieved. The
  same anchor at a new hash supersedes the old item. Identical text at two anchors is two items.

### 7.2 Prefix-aware assembly

```
[tool schemas][system: tack instructions, instruction-file headings and always-load sections]   ← never changes in a session
[compacted: summaries · folded-in instruction updates]                                           ← rewritten only at compaction
[history: every request's messages since the last compaction, append-only]
[tail: context updates · new instruction sections · new auto-context · session facts · message n]
```

- **Retrieved context is a cumulative budget, not a per-turn one** (owner's pick). Whatever enters at the tail stays in
  history until compaction, so a per-turn allowance would pile up: four turns of 1,600 tokens of auto-context is 6,400
  tokens of a 16k window. So the auto-context and instruction-section budgets (§2.3, §7.4) count everything of their
  kind currently in the prompt since the last compaction, live or dead, and a turn adds only items not already there.
  The other choice, stripping each turn's retrieved context when the turn ends, was rejected: it would re-prefill the
  whole previous turn, tool loop included, at the start of every new one.

- **A turn prefills only its tail.** goinfer reuses the longest cached prefix that matches (`sessionLRU`), across
  conversations too (KV2), and in whole blocks (KV3). If nothing before the tail changed, a turn prefills only its new
  messages. One change early in the prompt makes everything after it prefill again (§7.8).
- **Nothing before the tail changes between compactions.** Retrieved context enters at the tail of the turn that
  retrieved it, then becomes history.
- **No per-session or per-day bytes in the stable prefix.** goinfer's census found Claude Code opens its system prompt
  with a per-conversation hash at token 22, which stops two conversations from sharing an ~18,000-token preamble
  (goinfer `docs/integrations/claude-code.md`, measured in `docs/measurements/kv0-traffic-2026-10-13.md`). tack puts the
  date, session id and workspace facts in the tail, so a new session's prefix hits what the last one left in goinfer's
  cache.
- **Instruction files that change mid-session** arrive as a context update at the tail and are folded into the
  compacted block at the next compaction — never into the system prompt, which stays byte-identical for the whole
  session so that it keeps its cached prefix and can be shared across sessions (KV2).
- **What else breaks reuse.** Changing the tool list (the chat template renders tool schemas into the prompt), the
  system prompt or the thinking setting, adding or removing an image, or switching models. So the tool list is fixed for
  a session: plan mode is enforced when a tool runs, and skills load through a tool instead of adding tools. Every break
  is a `cache.broken` event with its cause and the tokens it re-prefilled.
- **Eviction.** "Evict now" re-prefills from that item onward; the inspector shows the cost first. The default is to
  evict at the next compaction.
- **Residency.** goinfer keeps a bounded number of sessions' KV in memory and can move idle ones to disk
  (`-session-dir`, its tiered KV). A session that returns after another has taken its place pays a re-prefill or a disk
  load. tack keeps one active session per model warm at a time, and the inspector says when a turn started cold.
- **Measured:** the reuse share (reused ÷ prompt tokens) and time to first token, per turn; E1 reports both per arm.
  *Proposed* target: at least 80% of prompt tokens reused after turn 3. (The reuse split comes from goinfer's G3, §13.)

### 7.3 Retrieval tools

- **`search(query or queries[], k, max_tokens, path)`** returns hits with file, lines, score and text, packed by ken's
  `applyTokenBudget` to a budget that defaults to a share of the window (*proposed* 15%).
- **`symbol(name, path, with: callers, callees or tests)`** given a name, returns the definition's text with its line
  numbers, plus the requested sites as `file:line` and one line of context each, not their full text, and for tests
  the `go test -run` command that runs them; given only a path, the symbols defined there. `references` stays with
  `grep`. Next to search, this is the main token lever: a function instead of a 2,000-line file, which in a 16k
  window is the difference between fitting and not.
- **`read(path, lines?)`.** Over a size threshold (*proposed* 200 lines, set by E1), a whole-file read returns ken's
  outline and the first screen, with a hint to read a range or a symbol. Explicit ranges always work.
  - `[run] lean_results` (off by default; calibration §16.1) cuts a whole-file read at 80 lines and `grep` at 30
    matches, each with its narrowing hint, so exploring takes less of a 16k window.
- **`grep` stays.** Exhaustive enumeration (renames, audits) is grep's job, as ken's README says.
- Tool descriptions steer "where" and "how" questions to `search` and `symbol`, and "every occurrence" questions to
  `grep`. E1 measures whether a small model follows them.

### 7.4 Auto-context

Before a turn the daemon can run ken over the user's message (and the previous turn's summary line) and propose items.

- **Modes:** `off`; `suggest` (the default until E1 decides: candidates appear in the inspector and one click adds them);
  `auto` (the top items under a token budget go into the tail).
- **Selection:** ken hybrid search, k = 8; drop items already live at the same hash; drop those under a score floor;
  pack to the budget (*proposed* 10% of the window, about 1,600 tokens at 16k, cumulative until the next compaction as
  §7.2 explains, an E1 parameter); expand to `symbol` when the message names an identifier ken knows.
- Every auto item records why it was chosen, and the inspector shows it. `off` is a competing arm in E1.

### 7.5 Staleness and external edits

- ken publishes a change event per flush — generation, changed and deleted files (§12 K3). The ledger finds live items in
  those files and re-resolves each through its anchor: by symbol where ken knows one; otherwise by finding the old text
  near its old place, since lines inserted above an item move its line range onto unrelated text. Same hash: nothing
  happens. New hash: the item turns `stale`. Not found: the item turns `moved`, and the model is told.
- **Self-edits and external edits differ.** The daemon knows which writes its own tools made and records their
  post-image hashes, so a change that matches one is not news to the model. Changes made by one of the session's
  approved commands (a `gofmt -w`, a code generator) also count as the session's own: the model asked for them. They
  are attributed by content, not timing: before `bash` reports `tool.finished`, it compares the workspace against the
  snapshot taken before the command (§6.8) and records the post-image hashes of every file it changed. ken's watcher
  republishes about 2 s after a change, long after a fast command has exited, so asking "was a command running?" when
  ken's event arrives would misfile most of them. Anything else — the owner editing in VS Code, another session, a
  `git checkout` — is external.
- For an external change to an item the model used in the last few turns, or a pinned one, the next request's tail
  carries a `context_update`: a unified diff from the text the model saw to the current text, or the current text if the
  diff is larger.
- **Edit safety.** `edit` checks the region it changes, not the whole file: the model sees spans, so a whole-file check
  would refuse most edits. The `old_string` must match exactly, and the spans of the file the model has seen must hold
  no external change it has not been shown. Otherwise `edit` refuses and returns the diff, so the model never overwrites
  a change it has not seen.
- **Whitespace-tolerant matching** (`[run] edit_tolerances`, in the C6 bundle). Checked against the common
  approach in other harnesses on 2026-11-08 (owner): exact match, then trailing whitespace, then indentation and
  blank lines, with fuzzy matches only shown in the error and never applied.
  - **Already covered:** "all whitespace ignored" covers the trailing-whitespace, indentation and blank-line steps in
    one, in `.go` files, at exactly one place, and only when the file still parses. A failed edit already shows the
    closest lines of the file. Fuzzy matching was replayed and dropped, because it applied wrong edits.
  - **What it is worth:** the replay rescued 4 runs in 551 (`e1-calibration-c6-tolerances-2026-10-27.md`). Most edits
    fail on text the model got wrong, not on whitespace. In markdown, the same tolerance would have rescued 1 edit in
    1,655 runs (15 failed edits replayed, 2026-11-08), so it stays limited to `.go`.
  - **Tokens, not bytes.** Both tolerances compare Go tokens (`go/scanner`), so whitespace is ignored only between
    tokens: every literal, identifier and comment must match as written, and an `old_string` with `"foobar"` no longer
    matches a file's `"foo bar"`. The kept rescues still apply (`TestTolerancesReplayKeptRescues`). Decided as the
    design review's §5.2 (Francis, 2026-11-21).
  - **Proposed for P1, not C6: gofmt after an edit.** When a `.go` file was gofmt-clean before the edit, run
    `go/format` on the result. Then only the edited region changes, and the model's indentation slips are fixed.
    - Read state takes the formatted text, and the result says the file was formatted.
    - A later edit that quotes the model's unformatted text still matches through the whitespace tolerance.
    - It improves the diff a person reviews, not the pass rate. Re-indenting `new_string` to fit the file matters
      for Python and YAML, so it waits until tack edits repos in those languages.

### 7.6 Compaction with re-retrieval

With a 16k window, compaction is routine rather than rare, and it breaks the cached prefix after the system part, so it
runs in steps sized to pay for the re-prefill. *Proposed* trigger: dead weight (§7.1) passes a share of the window, or
the history reaches 70% of its budget, whichever comes first; the oldest half is then summarized.

1. Summarize the oldest turns with the main model's `-fast` alias, in chunks of about 4,000 tokens, so no single call
   reads the whole history.
2. Rebuild: the system prefix exactly as it was; then the compacted block (the summaries, with any instruction updates
   folded in); pinned items at their current hashes; and the most recent turns verbatim. Stale and superseded items are
   dropped, not carried.
3. Re-retrieve: run ken over the summaries' open threads, so current code comes back instead of old dumps.
4. Record a `compaction` event with the before and after composition; the inspector shows what left the window.

**The first compaction point built: observation masking** (`[run] mask_observations`, off by default;
`internal/loop/mask.go`; calibration §15.2, chosen by Francis on 2026-10-31).
- **The trigger:** the last prompt reaching 75% of the served window. After a compaction, the next waits until the
  prompt has grown by 10% of the window past the first prompt after it, so each compaction costs one re-prefill and
  history that cannot be masked is not rewritten every request.
- **What it rewrites:** a read of a file that a later read covers, and a command's output older than the last 3
  requests, each become a one-line stub shorter than what it replaces. A covering read must have succeeded, been
  returned whole (not cut to fit), and seen the same version of the file: no edit or write of it, and no call that may
  change files (bash, or any tool not known to only read), between the two. Each result is rewritten at most once.
- **The record:** a `compaction` event lists every stub, so `loop.Rebuild` replays it.
- **The cost:** one re-prefill from the first rewritten message, each time it runs.
- **Reacting when stuck** (`[run] compact_at_cliff`, off by default; calibration §16.2). It does two things:
  - **At the cliff:** at a turn's first "window nearly full" note from `fit_window` where something can be stubbed,
    a compaction runs before the next request. Besides the above, it stubs grep and glob output and whole-file reads
    from before the last 3 requests. The trigger is `cliff`. A read that superseded an earlier range read, or a read
    kept that way, is kept whole.
  - **When stuck:** when `stop_repeats` would end the turn on a call answered with that note, it compacts the same
    way and lets the turn go on, at most twice a turn. The trigger is `stuck`.
- **Progressive widening** (`[run] widen_repeats`, off by default; built, not yet screened). A whole read or a grep
  whose base-cap result was shown, and is asked for again unchanged, is shown with 3 times its cap, then with none.
  - It runs once; the tool returns its base-cap view too.
  - A result replaced by the nearly-full note, or cut, was not shown whole: it freezes the chain at the last level
    that fit. A changed output starts the chain again, and a compaction clears the chain of each call it stubs.
  - Repeats are counted on what was shown, as without it, so a widening step starts the count again, at most twice a
    chain.
  - Francis split it from `compact_at_cliff` on 2026-11-01. The data put the repeat loops at the cliff, where widening
    does not apply.
- **The summarizing step is built** behind `[run] summarize`, off by default and not an E1 arm setting (P1 step 6;
  `internal/loop/summarize.go`, `summarize_live.go`). It runs when masking cannot bring a prompt past 75% of the window
  back under it, and summarizes the oldest half of the turns before the last 3 requests. The `compaction` event logs
  the summary word for word, so `loop.Rebuild` replays it. **Re-retrieval (step 3) is built** behind
  `[run] summary_retrieve`, off by default (`internal/loop/summary_retrieve.go`). The summary's open threads (its
  "In progress" and "Next steps" lines, then its anchor symbols) are searched through ken, and the hits, within
  `summary_retrieve_share` percent of the window (default 10), end the summary message, so they come out of what the
  summary frees. **Not yet built:** the dead-weight trigger, which waits for P2's ledger.
- **How the summary is written, when the summarizing step is built** (from Hermes Agent's compaction, 2026-11-08):
  - **Fixed headings:** goal, constraints, done, in progress, decisions, files, next steps.
  - **An anchor list taken mechanically, with no model call:** paths, symbols, commit hashes and error strings,
    found by pattern in the turns being compacted and copied exactly, never paraphrased.
  - **Every user message kept word for word,** the task statement first.
  - **Updated, not rewritten:** a later compaction gives the summarizer the previous summary to update. It still writes the
    whole body each time, and a line it leaves out is lost (`docs/measurements/m0-summary-lines-2026-12-03.md`).
  - **In context** (`[run] summary_in_context`, in `interactive-v1`; `internal/loop/summarize.go:SummarizeInContext`). The
    summary is asked for in one request that is the conversation's next request with the ask added to its last message,
    sent to the `-fast` alias, which shares the main model's KV slot. The server then reuses the prefix it holds instead
    of reading the turns from nothing: on nobara a chunked call of about 7,000 tokens took 111 s
    (`docs/measurements/e1-interactive-live-2026-12-07.md`). When that request and its 2,048-token reply would not fit
    the window, or the reply calls a tool or lacks the headings, the chunked summarizer writes the summary.
  - **By statements** (`[run] summary_statements`, off by default and in no profile, needs `summarize`; ADR-012;
    `internal/loop/statements.go`). M1's rule said drop (`docs/measurements/m1-summary-statements-2026-12-04.md`), and the
    owner kept it as an opt-in. The summarizer is shown the previous body with its lines numbered, and answers with one
    forced tool call of lines to add, change or end. tack checks and applies them, and a line no statement names stays,
    byte for byte.
    - A change or an end under Constraints or Decisions needs a quote, word for word, from the turns just read. The goal can
      be changed, not ended. A bad statement is dropped and counted.
    - The body is limited to 6,000 bytes: the oldest Done lines go first, then the oldest Files lines, and no others.
    - A call that fails keeps the body as the calls before it left it.
  - **A fallback when the summarizer fails** or returns something without the headings: a summary built from the
    anchor list and the user messages alone, so the step never drops turns with nothing in their place. A local
    `-fast` model is more likely to return junk than the hosted models Hermes uses.
  - **Not taken: summarizing every turn** (Hermes's opt-in "micro-compaction"). It rewrites history each turn, so the
    prefix breaks each turn. Hermes's own docs say it may cost more than it saves, and its passes took a median of
    about 31 s on a small local model.
- **Proposed: pinning what faults** (`[run] pin_faulted`, off by default; from Pichay, arXiv 2603.09023, which treats
  the window as the top of a memory hierarchy). Added 2026-11-07 (owner).
  - **A fault** is the model asking again for a result a compaction stubbed: a read of the same path, a grep or glob
    with the same pattern and scope. Shell commands are not counted, since rerunning a test after an edit is normal.
  - **Pinning:** a faulted read is kept whole by path at later compactions, and a faulted grep or glob by its pattern.
    An item that faults twice is not stubbed again for the rest of the session, which stops thrashing.
  - **Batched, never per turn:** pinning only changes what the next compaction stubs, so the cached prefix still
    breaks once per compaction, not on every fault.
  - **The evidence** (the 28 C-series sessions in `~/tack-runs/e1/c*` with a compaction event, counted 2026-11-07):
    38 of 149 stubbed results were asked for again (19 exactly, 19 by the same path or pattern). By kind: reads 23 of
    48, shell commands 12 of 19, grep 3 of 75, glob 0 of 7. Pichay reports a 0.0254% fault rate in its replay; tack's
    25% shows a 16k window with a small model is far from that. The sample is small, so the read figure is rough.
  - **The trade-off:** pinned reads keep more in the window, against the limit that masking relieves. It needs its own
    screen against `compact_at_cliff` alone.
  - **A metric now, at no cost:** the fault rate by kind, from the existing `compaction` events and tool calls, as a
    mechanism metric for the `mask_observations` and `compact_at_cliff` screens.

**Transcripts as a corpus.** Exported transcripts form a second ken workspace, so `search` can be scoped to past
sessions ("what did we decide about the KV floor?"). It uses ken's markdown chunker and needs no ken change.

### 7.7 What the user sees

The inspector (a TUI pane in P2, an app panel in P4):

- The window as one stacked bar — instructions, tools, history, retrieved, tool outputs, tail — shaded reused against
  prefilled.
- The item list: kind, source, file and lines, tokens, age in turns, state, why. Actions: pin; exclude (a per-workspace
  list that auto-context and `search` honour); evict.
- Per request: tokens, reuse, prefill time, decode rate. Per session: totals and the reuse share. Per day: the usage
  table.
- Estimates say *estimate*; counts from goinfer say *exact*.
- **No "tokens saved" meter.** A live session has no measured counterfactual. The comparative claim lives in E1's record,
  with its method, where it can be checked — the same kind of claim as ken's README number.

### 7.8 KV reuse: what is exact and what is not

Under causal attention the keys and values at position *i* depend on every token before *i*, so a change at position *p*
invalidates every cached entry after *p*. Exact reuse ends at the first changed token. (This corrects the conversation
that led to this doc, where re-prefilling "only the stale spans" was floated.)

1. **Exact (engineering, P1–P3).** §7.2's append-only rule is what makes goinfer's prefix reuse pay off. goinfer already
   reuses the longest matching prefix (`sessionLRU`) and persists sessions (`-session-dir`), which is what tack uses
   first. Its KV architecture adds content-addressed blocks, and its planned disk tier (KV7, on goinfer's own schedule,
   §13) will turn a session resumed after a restart into a prefix hit.
2. **Approximate (research, P6).** Reusing a span's KV at a new position or after a changed prefix means recomputing a
   subset of tokens to repair cross-attention (the CacheBlend line of work; P6 starts with a prior-art read). It changes
   numerics, so it can only ship behind goinfer's fidelity gates (margin-required non-inferiority, `internal/fidelity`),
   and only if P3 shows long sessions still pay a large re-prefill once the exact rule is in place.

---

## 8. Running the model

### 8.1 goinfer on the Mac: bundled, run as a child

- **One install (D7).** The app carries `goinfer-serve` built for darwin/arm64 with Metal, beside `tackd` (§11.1), and
  ken's embedding model in its resources; the CLI install (the Homebrew cask) uses the same binaries. A user installs
  nothing else, and a first run needs no network beyond the model download (§11.12). Each tack release pins one goinfer
  version, and the daemon refuses a mismatched helper.

- tack runs `goinfer-serve` as a supervised child on loopback with a random per-start `-api-key`, an `-admin-socket` for
  load and unload, and a `-session-dir` under tack's state directory.
- **Why a child and not in-process.** goinfer would link without cgo, but the model is the most memory-hungry and most
  crash-prone part of the system, and the daemon holds every session. A child can be restarted, killed for memory, or
  upgraded without losing a session. Revisit only if P6 needs KV control the HTTP API cannot give.
- **Lifecycle.** Started on demand; the model loads through the admin socket and unloads after an idle timeout
  (*proposed* 10 minutes); the child exits after a longer idle.
- **Admission.** Before loading, tack asks goinfer for its own fit plan — goinfer's `CLAUDE.md` says it for the CUDA box,
  and it holds here too: a fit check is the server's plan, not arithmetic — and declines to load if the plan does not fit
  beside current memory pressure.
- **Memory guard.** At run time tack watches macOS's memory-pressure level (`kern.memorystatus_vm_pressure_level`). Not
  swap counters: other apps move them, and goinfer's own gates read them only as context (its 2026-10-15 rule reads the
  process, not the system). Not RSS either, which inverts under pressure on Darwin. At *warning* no new job starts on the
  Mac's model; at *critical* the model unloads and the session moves to nobara's server if one is configured, or waits.
  tack keeps those triggers unconditional rather than gating them on the child's own footprint ratio: on a 16 GB Mac an
  external app pushing the machine to critical needs `goinfer-serve` to yield memory immediately.
  G4's test reads the goinfer child's own footprint against its plan while a scripted day load (Xcode and a browser
  open) runs.
  - **Measuring the child and running the G4 soak (prior-art notes, 2026-12-22):** `internal/models/supervisor.go:Supervisor.PeakRSS`
    only reads post-exit `Maxrss`. For G4's live check, read Darwin `proc_pid_rusage(childPID, RUSAGE_INFO_V4, ...)`
    through `purego` in `internal/proc` (`CGO_ENABLED=0`; `purego` is already pinned for
    `internal/sandbox/sweep_darwin.go:check`, and `internal/models` already imports `internal/proc`): one call yields
    live `ri_phys_footprint`, `ri_lifetime_max_phys_footprint`, and `ri_diskio_bytesread` (which catches silent `mmap`
    weight page-cache thrashing even when `vm.swapusage` reads 0 MB). G4's soak harness (a Go tool under `tools/`, no
    Python) should mix sustained short decode turns with periodic 8k–16k prefill bursts and record per-minute throughput
    drift alongside `phys_footprint`, `disk_read_bytes`, `kern.memorystatus_vm_pressure_level`, and Darwin's unprivileged
    thermal level (`notify_register_check("com.apple.system.thermalpressurelevel")` + `notify_get_state` via `purego`)
    so thermal throttling is separated from memory reclamation.

### 8.2 goinfer on nobara

- **The owner's default until E0 says otherwise** (§2.3): tack on the Mac, the model on nobara's RTX 2070 SUPER. tack
  connects to nobara's `goinfer-serve` like any goinfer, on its tailnet address with `-api-key` and `-allowed-hosts`.
- **On demand, the same shape as the Mac's child (§8.1)** (owner, 2026-10-17). No tack-facing server runs all day:
  - **It starts when a session needs a model.** The preferred mechanism is systemd socket activation through a user
    unit on nobara, so the first connection to the tailnet port starts `goinfer-serve` and loads the model. Otherwise
    the daemon runs a start script on nobara over ssh.
  - **It unloads after an idle timeout**, 15 minutes by default, set in `config.toml`, and the process exits after
    that.
  - **The first request waits for the load.** The TUI's status line says so ("loading model on nobara") until the
    model serves.
- **It never starts beside a timed run.** goinfer's rule is that nothing runs beside a timed job, and its night queue
  measures on the same card.
  - The start refuses while goinfer's timing lock (`scripts/timing_lock.py`) is held. tack reports nobara as busy and
    offers the Mac's model.
  - **From the start until its model is gone, `tack serve` holds the timing lock shared**, as a loader (`timing_lock.py
    run --shared`; owner, 2026-12-01, #271). A timed run then queues behind the load instead of starting into it. The
    hold ends when the model is stopped and the child has exited: the idle unload, a yield, a failed load once its
    child is stopped, or tack serve's exit. The kernel drops the flock if tack serve dies, and goinfer-serve never has
    the descriptor, so a crash leaves no hold; the record it leaves is removed by the next reader
    (`internal/eval/timinglock.go:sharedHolders`).
  - **So a timed run waits for as long as tack serve's model is loaded, with no bound** (the owner's decision, #271).
    The hold ends only when the model stops: after `[serve] idle_unload` without a request (15 minutes by default), or
    when tack serve exits. A session that keeps sending requests keeps the model loaded, and a timed run behind it
    waits throughout. **Nothing in tack bounds that wait.** Every request to `/v1/` counts as use, including a
    client's keep-alive traffic (a periodic `/v1/models` to keep a connection or the model warm), so such a client
    keeps the hold for as long as it runs; `/tack/status` does not count. What the waiting run does, as read at goinfer
    d4e288def:
    - `timing_lock.py run` refuses at once with exit 75; with `--wait S` it waits up to S seconds, then refuses with
      75.
    - `night.py serve`, the always-on runner, asks for the lock without waiting on every pass (every 30 s,
      `NIGHT_SERVE_POLL_S`). While it is held, the job stays queued and is tried again on the next pass, with no
      bound.
    - `night.py run`, the deadline runner, waits up to 30 minutes for each job (`NIGHT_LOCK_WAIT_MIN`), then skips it
      ("skipped: timing lock held").
    - Its `before_queue` step, which stops a tack-facing server (G6, below), needs the lock exclusive too. So while
      the hold is on, the queue does not stop tack serve; it waits for it.
  - **The hold keeps a timed run out only while `timing_lock.py` never removes or replaces the lock file.** A flock
    belongs to the file, so a run that took a new file at the same path would not see tack serve's hold. As read at
    goinfer d4e288def (`scripts/timing_lock.py` last changed in 124919306), it only opens the file, creating it if
    missing, and truncates it; its deletes and renames touch only loaders' records. A change there would void this,
    so the yield stays: on every request and every tick tack serve checks the lock, and stops a loaded or loading
    model while a timed run holds it (`internal/serve/serve.go:Front.yield`).
  - **The yield fails closed.** A lock tack serve cannot read cannot show that no timed run holds it, so the model is
    stopped and the front is busy, naming the fault, not a timed run. The fault is logged once each time it changes.
    A hold that cannot be taken while the lock reads (a record it cannot write) fails the start instead, and the next
    request tries again.
  - As a safety net, goinfer's night queue stops a tack-facing server that is still running when the queue starts
    (§13 G6). It does so under the lock, so it reaches a tack serve that holds no model: a stale one, or one whose hold
    was lost.
- tack does not manage the remote server's memory; goinfer's own guards on that box do (CUDA checks the KV against free
  VRAM at load). tack reads its status and its served window.
- The tailnet is the transport: WireGuard-encrypted, reachable from the Mac anywhere. The daemon and TUI can also run on
  nobara directly, next to the GPU.

### 8.3 Small jobs

**A side job never costs an open turn its cache.** On the 8 GB card the 7B at a 16k window leaves little room, and a
side job on the same model (`-fast` shares its weights and slots) brings a different prefix into goinfer's KV. If that
evicts the open turn's blocks, the turn re-prefills its whole prompt right after the owner clicks Allow. So while a turn
is open, a side job on the same model runs only if goinfer reports a free slot; otherwise it waits for the turn to end
or is skipped (a permission prompt shows the command without the model's explanation). goinfer's G7 (§13) would let
tack pin the open turn's blocks instead.

| job | model | gate |
|---|---|---|
| session titles, commit-message drafts | a small model if memory allows, otherwise the main model's `-fast` alias | E2 (§15.1) |
| shrinking build and test logs before they enter context | deterministic parsers first (`go test -json`, compiler error formats); the model only for unknown formats | E1: no task loses information it needed (paired) |
| compaction summaries | the main model's `-fast` alias, in 4k-token chunks (§7.6) | E1: paired pass rate with and without compaction-heavy tasks |
| reranking auto-context candidates | ken's own reranker (aikit `encoder`) before any LLM | precision@k on a labelled set |
| explaining a command in a permission prompt | the small model | owner review; it explains, it never decides |

### 8.4 Which models

goinfer's records give one working agent configuration (Qwen2.5-7B-Instruct `q4_k_m` on nobara) and a list of
checkpoints not yet measured under an agent: `phi3-mini-4k`, `granite-4.0-h-tiny`, `gpt-oss-20b`, `gemma-4-26b-a4b`
(`docs/integrations/opencode.md`). The Mac attempts used the CPU path; Metal has not been tried for agent use. E0
measures the candidates on both machines, Metal included, and picks the default per machine (§15.1). `phi3-mini-4k`
is out: goinfer has no tool-calling template for it (E0 pre-registration, amendment 5).

---

## 9. Protocol

### 9.1 Transport

- JSON-RPC 2.0, newline-delimited (ACP's framing), over a Unix domain socket. Besides the file mode, the daemon checks
  the peer's uid (`LOCAL_PEERCRED` on macOS, `SO_PEERCRED` on Linux).
- **Socket paths are short.** macOS limits a Unix socket path to 104 bytes. `~/Library/Application Support/tack/`
  paths fit, but test directories under `/var/folders/…` often do not, and `bind` then fails with `EINVAL`. Tests make
  their sockets through a helper that uses a short `/tmp/tack-…` directory, and the daemon checks every socket path's
  length at startup with a clear error.
- `--no-daemon` hosts the core in-process over an in-memory transport, for CI and scripts.
- Later, not v1: the same protocol over WebSocket and TLS for a remote daemon (the app on the Mac, the daemon on nobara),
  with bearer auth and rate limiting. ken's HTTP transport (ADR-041) is the template.

### 9.2 Methods (sketch; Appendix A has examples)

- `initialize` — versions and capabilities, and the client token from `client.token` when the client has one. The token
  is checked once and marks the connection as privileged; it never travels in any other method's parameters, so a debug
  log or a fixture recorder cannot capture it.
  - **Every other method needs a privileged connection** (owner, 2026-11-17, from a security review). The socket is 0600, so a
    process running as the owner can reach it, a command the model ran among them if the sandbox let it; reaching it must
    not be enough to open or read a session. The sandbox does not let it (§6.6: tack's socket and state are out of reach,
    and the macOS escape tests, `TestDaemonSocketIsOutOfReach` and `TestClientTokenIsOutOfReach`, hold it); the daemon no
    longer relies on that alone. A client that cannot read `client.token` can initialize and do nothing else. `tack run`
    without the daemon makes a token for its own in-process Core and presents it on its own pipe.
  - **Privileged is not attended.** A permission question waits only for a client that is privileged and says at `initialize`
    (`client.attended`) that a person is at it: the TUI, the app. A privileged client that is not attended (`tack run`, in
    process or through the daemon) is not someone to wait for, so its question is denied at once as `no_user`, as when such a
    client had no token. Without this a headless `tack run --edit`, now privileged, would wait forever for an answer. Only a
    privileged connection can claim it.
  - **Auto needs the owner's confirmation.** `session/new` in `auto` is refused unless it says `confirmed: true`, which the
    CLI sets only for a start in auto the owner chose (`-mode`, his own config, an edit task he started). This is a marker for
    the daemon to hold a client to, not a defence against a client that holds the token: the token is the boundary.
- `workspace/open {root}`, `workspace/trust {root}`, `workspace/list`, `workspace/status` (index warming or ready, file
  count, ken generation); notification `workspace/indexing`. (`workspace/trust` is built: it needs the client token, records
  the grant for the repo's `.tack/config.toml` as it is now, and refuses a file that does not parse; §6.6.)
- `session/new {workspace, model, mode}`, `session/list`, `session/get`, `session/subscribe {session, from_seq}`,
  `session/unsubscribe`, `session/prompt {session, content}`, `session/steer {session, content}` (built: queued for the running turn's next request boundary; refused with no turn running), `session/followup {session, id, action}` (built: send or drop a queued follow-up), `session/cancel {session}` (built: ends the running turn, denies a pending question as the user "cancelled", turn.end cancelled; a no-op when idle; needs the client token),
  `session/fork {session, at_seq}`, `session/rewind {session, to_seq}`, `session/setMode`, `session/setModel`,
  `session/archive`.
- `permission/respond {session, seq, id, decision, scope, note?}` — seq and id name the question (`permission.requested`); decision allow or
  deny; scope once or session; a deny's note reaches the model (docs/design/proposal-tui-protocol.md). This and
  every other method that changes permissions, mode, trust or halt state is refused on a connection that did not
  present the client token at `initialize` (§6.6).
- `workspace/complete {session, query, limit?}` (built: `@` path completion, a subsequence match ranked base name first then shorter; leaves out .gitignore'd paths, secrets, vcs and dependency trees and symlinks, for completion only; needs the client token; docs/design/proposal-tui-protocol.md §3).
- `session/list {workspace?}` (built: every session in the store, newest first, with id, workspace, created, model, current mode, parent, last_turn_at, status (running, interrupted, held or idle), pending, how many questions wait for an answer now, and title, the first line of the first prompt as typed, without the notes tack puts around it; read from the logs, except that a running turn and its question are the daemon's own, each from where the last call stopped; needs the client token; docs/design/proposal-tui-protocol.md §4).
- `context/get {session}`, `context/pin`, `context/exclude`, `context/evict`, `context/suggestions`.
- `files/read {workspace, path, lines}` for previews (clients never read the filesystem), `files/diff {session, from, to}`.
- `usage/summary {since, utc}`: the usage table by day and model server (§7.7); a later grouping adds a `group_by`.
- `servers/add {url, token}`, `servers/list`, `models/list`, `models/status`, `models/load`, `models/unload`.
- `daemon/status`, `daemon/halt`, `daemon/resume`, `daemon/shutdown`.
- `config/get`, `config/set`.
- Notification `session/event {session, event}`.

### 9.3 Types, rendering payloads, conformance

- **Go types in `internal/proto` are the source of truth.** A generator emits JSON Schema and Swift `Codable` types into
  `apps/macos/`; CI fails if they are stale. The owner's goduct project (Go to TypeScript types) is prior art; whether its
  intermediate form can take a Swift emitter is a P0 question, and if not, the generator is small.
- **Fixtures.** `proto/fixtures/` holds golden transcripts: requests, responses and events. Go tests replay them against
  the daemon; Swift tests decode, re-encode and compare after normalization. A change that breaks a fixture fails both
  sides in the same CI run.
- **Tool output is text, never terminal control** (from the same library's safety-bypass group, 2026-11-02).
  - The daemon replaces control characters in tool output, except newline and tab, with a visible escape before any
    client or the model sees it.
  - The carriage return of a CRLF stays too. It overwrites nothing, and a model copies those lines into `edit`, which must
    match the file. Any other carriage return is escaped.
  - Otherwise a command's output could move the cursor, rewrite earlier lines, or forge an approval prompt in the
    TUI, or set the clipboard through OSC 52.
  - `internal/loop/control.go:escapeControl` does this in `runTool`, right after redaction, and on the build note.
- **Clients never parse markdown or diffs.** The log stores the model's raw output (§6.2); what clients receive in
  `session/event` is rendered from it by `internal/render`: blocks — paragraph (inline runs of text, code,
  emphasis, links), heading, list, code (language, text, highlight spans), table, quote, rule, image, diagram. Highlight
  spans are `(start, end, class)`, with classes from chroma's token types. Every text position in the protocol —
  highlight spans, intra-line diff ranges — counts UTF-16 code units, the unit both Swift's `NSString` and Qt's
  `QString` index by. Diffs arrive as hunks with line kinds and intra-line ranges.
- **Streaming.** `assistant.delta` carries raw text for the open block. When a block closes (a blank line outside a
  fence, a fence close, the end of the turn), `assistant.block` carries the parsed block. Clients show the open tail as
  plain text (monospace inside a fence) and swap in the parsed block. The daemon re-parses only the open block (goldmark
  over the text since the last closed block), so the cost stays linear in the message length.

### 9.4 ACP adapter

`tack acp` speaks ACP to an editor and bridges to the daemon: ACP's `session/new`, `session/prompt` and `session/cancel`
map to tack's methods; tack's events become ACP `session/update` notifications; tack's permission requests become ACP
`session/request_permission`. That puts tack in Zed, Neovim, Emacs, and JetBrains as its support lands. It is P5 work,
and small, because tack's session model was drawn close to ACP's.

---

## 10. CLI and TUI

**Commands**

- `tack [-mode plan|ask|edits|auto]` — the TUI, in the current directory's workspace. It starts in the `-mode` given, else
  `[session] mode` in the owner's own `~/.config/tack/config.toml`, else `plan` (§6.6, "Which mode a session starts in"). A
  value that is not a mode is a usage error before anything starts.
- `tack run [flags] "<prompt>"` — headless (`--edit` for sandboxed edit tasks on macOS, `--daemon` to run over the
  daemon, `--json` to stream events); non-zero exit on failure or a budget trip.
- `tack fix [-task TEXT] "<test command>"` — make a failing test pass in the sandbox on macOS (§17.1).
- `tack sessions list|show|attach|fork|export`, `tack trace [-json] [-html FILE] <session>`, `tack usage [-since] [-utc]`,
  `tack rewind [-yes [-no-undo]] <session> [seq]`, `tack trust [-yes DIGEST] [path]`. (`tack ctx <session>`, the
  context ledger CLI, is not built yet — P2.)
- `tack models list [-server NAME]` (`models load|unload` are not built yet),
  `tack servers list|add|remove|set-main`.
- `tack halt [-reason TEXT] [-dry-run]`, `tack resume`,
  `tack daemon run|start|stop|status|logs|install|uninstall` (and `tack daemon --fake <fixture>`).
- `tack serve [-detach]` — the on-demand model server front (§8.2).
- `tack doctor` — one line each, ok, FAIL or n/a: the config (when missing, prints a bootstrap hint and still checks the
  workspace), the halt file, the daemon (with the `[run]` profile it
  applied, or, with none running, the one a daemon started now would apply), each configured server
  (answering and serving its model, with its window as the server reports it or from `ctx`, warning when neither gives a
  window that window fitting and compaction stay inactive until `ctx` is set; an on-demand server counts as "not started
  yet" only when nothing listens and is never started; a child's model is loaded only under `-load`, which prints
  goinfer's own fit line, runs the child from a directory of its own and refuses while a daemon is up), ken's index for
  the workspace, repository trust (`.tack/config.toml`, linked `git worktree` trust, and `go.work` `[sandbox] read`
  notes), the workspace's instruction file and its token size against the window budget, the sandbox, and the
  workspace's build check run in the sandbox within `-cap` (noting any `[[verify]]` ancestor/subdirectory near-miss).
  The build check is the workspace's `build` declared in
  `[[verify]]`, never its `commands` (which may be its tests), else `go build -o /dev/null ./...`, which writes nothing
  into the workspace (`internal/tools/buildcheck.go:BuildCheck`). A failed build check says whether the environment
  caused it (`internal/shell/envfail.go:EnvironmentFailure`), it ran to the cap, or the code caused it. Built
  (`cmd/tack/doctor.go`). ken's `doctor` and goinfer's `serve check` are the models.
- `tack eval models` (E0, §15). (`tack acp` is not built yet — P5.)

**TUI** (Bubble Tea): the transcript; a multi-line composer where `@` completes files and symbols from ken and `/` runs
commands; a status line (model and server, a model load in progress such as "loading model on nobara", what is in flight, mode, window fill and its reused share, ken state); toggled panes for the
inspector, changes and todos. Approvals appear inline with one-key answers: allow, deny, always, edit rule. A question ignores those keys for its first second, and says so, so that a key meant for the composer does not answer it; Esc still cancels at once (ADR-009). The e key opens a one-line editor holding the rule allowing for the session would add (more than one: Tab cycles); Enter sends it, and the daemon holds it to a narrowing of what it listed (§6.6; `permission/respond`'s `rule`).

**The start picker** (`internal/tui/picker.go`, ADR-011) opens first when the workspace has sessions the owner prompted and no
`-mode` was given. "New session" is the first row and selected; the others are this workspace's sessions, the last used
first, each with its title (the first line of its first prompt), when it was last used, its mode and its state. Enter opens the
selected row. Typing starts a new session, and the text goes to its composer. No session is made until then. A session left
in `auto` opens in `ask`, unless its turn is still running. One that cannot be opened leaves the picker up with the reason.

**The command table** (`internal/commands`, ADR-009) has a row for each command: its name, help, scope and keys. `/help`,
`/keys` and the popup that opens on a `/` at the start of a prompt are built from it. The popup narrows as a name is typed.
Tab or Enter fills in the selected command and does not run it; Enter runs a name that is typed whole. The app's keys join
the table in P4.

**What is in flight** shows on the status line while a turn runs.
- **A request** shows its number in the turn, its phase and the prompt's size: "request 2 · reading the prompt · ~2.4k
  prompt". The phase is "reading the prompt" until the first streamed token, then "writing".
- **Tools** show as "running bash" while one runs and as "running 3 tools" while more do; a call the screen never saw
  is "a tool". Tools running together are one phase, from the first start to the last finish.
- **The summarizer** shows as "summarizing".
- **The prompt's size** is tack's estimate, made before the request is sent (`request.sent`'s `prompt`). It is taken
  from the last reported prompt: a request grown since adds its new bytes, and one a compaction made smaller is that
  prompt scaled to its size. The estimate keeps its own state, apart from the window's check (`overWindow`).
- **Elapsed time** ticks beside the phase every second, from when its event arrived.
- **Every phase clears** at the end of the turn, and also on an error the loop will not retry, a halt, a hold, a
  budget, and the summarizer's answer or compaction, so no clock runs on for work that stopped.

Notes:
- **Where the time comes from.** The clock is the terminal layer's, a tick message into the model. The view stays a pure
  fold of the session's events, and a recorded stream renders the same frame every time.
- **Finished tools.** A finished tool's line ends with how long it ran, from its `tool.started` and `tool.finished` times.
  A call written off after a crash shows no time.
- **The limit.** goinfer streams a tool call only once it is complete, so for an answer that is all tool calls, "reading
  the prompt" lasts until the call arrives, through the writing too.

---

## 11. The macOS app

### 11.1 Stack

- SwiftUI, with AppKit where SwiftUI is weak: TextKit 2 `NSTextView` for the composer and long code views, `NSPanel` for
  the quick prompt. Observation (`@Observable`); Swift 6 language mode with strict concurrency.
- **macOS 26 (Tahoe) minimum (D5, decided).** The app uses 26's SwiftUI without availability checks. The CLI and TUI are
  plain Go binaries and run on older macOS anyway. By the time the app ships (P5, about spring 2027 at this doc's pace),
  Tahoe is the current release. **Apple silicon only**, matching goinfer's Metal path.
- The Xcode project is generated from `apps/macos/project.yml` (XcodeGen), so the agent edits YAML, not
  `project.pbxproj`. `make app` builds the Go binary for arm64 and hands it to the Xcode build, which copies it in as
  `Contents/MacOS/tackd` with code-sign-on-copy under the app's identity. A binary copied in after signing would break the
  bundle's signature, and the name `tackd` keeps it from colliding with the app's own `Tack` executable on a
  case-insensitive disk. `goinfer-serve` (Metal, from the pinned goinfer release, G9) is copied into `Contents/MacOS/`
  the same way, and ken's embedding model into `Contents/Resources/` (§11.11).
- SwiftPM dependencies: Sparkle 2 for updates. No markdown or highlighting libraries; the daemon sends blocks and spans.

### 11.2 Anatomy

```
┌ sidebar ────────────────┬ session ───────────────────────────────────┬ inspector ──────────────┐
│ ▾ goinfer               │ kv floor · qwen2.5-7b @ nobara · ask       │ Context  Changes  Todo  │
│   ● kv floor            │ reuse 86% · window 11.2k / 16k             │ ▇▇▇▇▇▇▆▆▃▂  11.2k / 16k │
│   ○ tool grammar        │ you: why does the flush fire twice …       │ instructions      1.9k  │
│ ▸ aikit                 │ ▸ search "watch flush rename"   8 hits     │ tools             1.1k  │
│ ▸ ken                   │ assistant: the rename arrives as …         │ history           5.6k  │
│                         │ ▸ edit internal/search/watch.go  +12 −3 ✓  │ retrieved         2.6k  │
│ + new session           │ ┌ allow bash? go test ./internal/search/ ┐ │ ⚠ 2 stale  pin  evict   │
│                         │ └ once · session · rule… · deny          ┘ │                         │
│                         ├────────────────────────────────────────────┤                         │
│ ken ● ready  nobara ●   │ composer   @symbol  /command      ⌘↩ send  │ turn 2.1 s · 41 tok/s   │
└─────────────────────────┴────────────────────────────────────────────┴─────────────────────────┘
```

- **Sidebar:** workspaces, then sessions, each with a status dot (running, waiting for approval, done, interrupted). The
  footer shows ken and the model server.
- **Session:** transcript and composer. Tool calls are collapsible cards (the goinfer demo's tool-call chip); an edit
  shows a one-line diff summary that expands to the full diff; thinking is folded.
- **Inspector tabs:** Context (§7.7), Changes (every edit in the session against its start, per file, revertible per
  hunk), Todo, Usage.
- Several windows; any session can open in its own.

### 11.3 Transcript rendering

- Rows are the daemon's blocks (§9.3) in a lazily laid-out list. Paragraph runs become `AttributedString`; code becomes
  monospace text with highlight spans mapped to the theme, and long code a TextKit 2 view; tables become a grid; mermaid
  stays text in v1 (if the owner's gomaid ships, the daemon can send SVG later).
- The streaming tail updates at most every ~33 ms, coalesced, and is swapped for the parsed block when it closes. A delta
  never re-lays out earlier rows.
- Selection works within a block, and a message or a whole session copies as markdown. Selecting across blocks would
  need the transcript in one TextKit 2 view; a P4 spike decides whether that is worth its cost.

### 11.4 Composer

A multi-line text view; `@` completes symbols and paths through the daemon (ken's `symbols` and path search); `/`
commands; drag-and-drop images and files (files over a size cap become ledger items by reference); mode and model
pickers; ⌘↩ sends, ⎋ cancels, ⌥↩ steers a running turn.

### 11.5 Approvals and review

- A permission request appears inline at the bottom of the transcript, and as a notification when the app is in the
  background. It shows the command, syntax-highlighted, with the parsed sub-command that triggered the question; the
  working directory; the sandbox state; and, when available, the small model's one-line explanation. Buttons: Allow
  once, Allow for session, Add rule…, Deny.
- In `ask` mode an edit shows its diff with Accept and Reject, per hunk when it has several.
- The Changes tab shows the combined diff since the session started or since a checkpoint; revert a hunk or a file;
  "Open in VS Code" uses `vscode://file/<path>:<line>`.

### 11.6 Context inspector and usage

As in §7.7, plus a per-day usage chart (Swift Charts: tokens, prefill and decode time, reuse share) and a budget editor.

### 11.7 Daemon, settings, servers

- On launch: make sure the LaunchAgent is registered (`SMAppService`), connect, `initialize`. On a version mismatch, show
  it and offer a restart.
- **Settings:** Model servers (goinfer on this Mac or on nobara, other local servers; a default model per role; the
  remote token goes to the daemon, which writes the Keychain); Permissions (default mode; a rules editor with a test field
  where a pasted command shows which rule matches); Sandbox (network policy, writable paths); Memory (idle timeout, the
  budget from goinfer's fit plan); Workspaces (ken chunker, excludes, auto-context mode, instruction-file budget);
  Budgets; Updates.
- Help shows a daemon log tail and `tack doctor`'s output.

### 11.8 Notifications, menu bar, quick prompt

- `UNUserNotificationCenter` with actionable categories: approval needed (Allow, Deny), turn finished (Open), budget hit.
- A menu bar extra: running sessions, approvals waiting, the model server's state and the Mac's memory pressure, Stop
  All.
- A global hotkey opens an `NSPanel` to start a session in a chosen workspace.

### 11.9 Performance budgets

*Proposed*, registered before measuring with Instruments and signposts at P4's exit:

- Streaming at the server's rate with the main thread never blocked for more than 16 ms.
- A 2,000-block transcript scrolls without dropped frames on the M1 Pro.
- Launch to interactive under 1 s with the daemon already running.
- Under 300 MB of app memory with 10 sessions open; the app's memory counts against the budget a Mac-side model needs.

### 11.10 Testing

- Swift Testing for view models, and for protocol decoding against `proto/fixtures/`.
- A fake daemon (`tack daemon --fake <fixture>`) replays a fixture for UI tests and SwiftUI previews.
- An XCUITest smoke run: open a workspace, send a prompt to the fake daemon, approve, see the diff.
- **A visual review loop.** The owner is a backend engineer; the app needs a cheap way to be looked at. Cowork can drive
  the built app with computer use and attach screenshots to each review.

### 11.11 Distribution

- The owner is a paid Apple Developer Program member with Xcode (D9), so builds are Developer ID–signed and notarized
  from the first app build in P4, not only at release.
- Not sandboxed (the App Sandbox forbids what an agent does); Hardened Runtime on, for the app and for `tackd`; one stable
  signing identity, which the Keychain items' access rules depend on; notarized with `notarytool` and stapled.
- A DMG and a Homebrew cask in `townsendmerino/tap` (ken's tap); a Sparkle 2 appcast with EdDSA signatures, hosted on
  GitHub Releases.
- **What is in the bundle:** the app, `tackd`, `goinfer-serve` (Metal), and ken's embedding model (about 60 MB), each
  executable signed under the same identity with Hardened Runtime and notarized together. Model weights are not in the
  bundle (§11.12). The licences of everything bundled ship in the app's resources, as goinfer's and ken's releases ship
  theirs.

### 11.12 First run

- The app checks the Mac's memory and offers the model E0 measured as the best fit for that size (the registry, §6.4),
  with its download size, speed on comparable hardware, and window. Choosing it downloads it through goinfer's own
  downloader (`hf:` references, sha256-checked, with progress), into the models directory goinfer uses.
- No model fits, or the owner prefers another server: the same screen connects Ollama, LM Studio, llama.cpp's server, or
  a remote goinfer by URL. Nothing about tack requires the bundled server to be the one in use.
- ken indexes the first workspace with the bundled embedding model, offline, while the model downloads.
- The app and the Homebrew install write a default `[ken]` section to `config.toml` with `model_dir` pointing at the
  bundled embedding model, since tack requires it to be explicit and without it a new user silently gets no search tool.
- **The open question is the 16 GB Mac** (risk R12): goinfer has no agent setup measured working there yet. E0 decides
  what the first-run screen says to a 16 GB owner — a smaller model with clear limits, or a recommendation to use a
  remote server — and it says that plainly rather than letting a model that does not fit fail later.
  - **Tier presentation note (2026-12-22):** key the picker on Apple Silicon's real `hw.memsize` tiers (`<24`, `24`,
    `32–36`, `48`, `64`, `96+` GB) and show 2–3 transparent options per tier (estimated footprint, context window, and
    IDE/browser headroom trade-off), with every entry backed by E0 measurements and `goinfer`'s own fit plan — never
    tack's arithmetic — and `<24 GB` honestly offering a 4B-class local option or a remote server.

---

## 12. Changes in ken

Each change goes to ken's Claude Code as a brief (ken's `CLAUDE.md` makes it the sole editor) and lands as a tagged ken
release that tack pins. **D6 (decided): tack uses ken in-process from the start**, so K1 and K2 come first, in P0. MCP
is not needed between tack and ken: in-process gives structured hits, change events and one process fewer; ken-mcp keeps
serving every other agent.

**What ken has today** (read at `611e12c`):

- The engine is internal: `internal/search` (`WatchedIndex`, `Index`, `Result{Chunk, Score}`) and `internal/structural`
  (`Index`, holding the `files`, `callers`, `defs` and `methods` maps). The public `mcp` package exposes `Cache`,
  `RepoBundle` and type aliases such as `type Result = search.Result` — enough for ken-mcp, not a library contract.
- The watch hooks are signals: `WatchedIndex.SetOnSwap` sends on a channel per publish (it exists for tests),
  `SetOnFlush` passes a message string (`internal/search/notify.go`).
- aikit's `chunk.Chunk` is `{File, StartLine, EndLine, Text, Tombstoned}`: no id and no hash.
- The token budget is `mcp/token_budget.go:applyTokenBudget`, with an unexported estimator, `approxTokens`.
- The match explanation is `mcp/match_explain.go:matchInfo`: lexical overlap only, by design.
- ADR-042 (a per-response index build id) is decided; no build-id field appears under `mcp/` yet.
- Snapshot reconcile on boot (ADR-039), the mmap'd model (ADR-045), staged warm-up, repo confinement.

**Asks**

| id | change | why tack needs it | phase |
|---|---|---|---|
| K1 | a public package, `ken/engine`: `Open(ctx, root, Options) (*Workspace, error)` over the watched index, the structural index and the snapshot; options for chunker, mode, model directory, mmap, enrichment, ignore files, dense retriever, staged warm-up | in-process use without internal imports | P0 |
| K2 | structured hits: `Hit{File, StartLine, EndLine, Text, Hash, Score, Rank, Gen}`, with per-arm ranks where the pipeline has them | ledger identity; the inspector's "why" | P0 |
| K3 | change events: `Subscribe(func(Change{Gen, Changed, Deleted}))` | staleness (§7.5) | P2 |
| K4 | the index generation in every result — ADR-042 implemented in the engine, so ken-mcp gets it too | items record the generation they came from | P2 |
| K5 | a symbol bundle: `Symbol(name, with)` returns the definition's text plus caller, callee and test sites with one line each | the `symbol` tool (§7.3) | P2 |
| K6 | export the token estimator | estimates on servers other than goinfer | P1 |
| K7 | a measurement: N workspaces in one process cost one model's resident memory (ADR-045's mmap should already give this) | several workspaces on a 16 GB Mac | P2 |
| K8 | latency and memory records for the in-process engine at the owner's repo sizes (goinfer, aikit, ken) | the daemon's admission budgets | P2 |
| K9 | section-level retrieval over markdown instruction files, with a section's heading path in each hit | long `CLAUDE.md` files read by section (§2.3) | P1 |
| K10 | hit text exactly as in the file: the enrichment label out of `Hit.Text`, and `Hit.Hash` over the text without it (a fix; ken-mcp already strips it) | the model sees only real lines; ledger identity (§7.5) | P1 |
| K11 | lines on every structural result: definition end lines, outline spans, each call site with its line and enclosing function | reads by symbol; `read`'s outline (§7.3) | P1 |
| K12 | the symbol at a line, with its span | step summaries; staleness by symbol (§7.5) | P1 |
| K13 | a structural index that follows edits: `Refresh(changed, deleted)`, and the watcher updating it | spans stay right after the session's own edits | P1 |
| K14 | qualified names: Go `pkg.Func` and `pkg.Type.Method`; a file holding only a type's methods is not its definition | names in a task resolve (§7.4) | P1 |
| K15 | the tests that call a symbol, with the directory to run them in; the calls a symbol makes | focused verification; `symbol`'s `tests` and `callees` (§7.3) | P1 |
| K16 | index memory composition table (`-tags=bench`): exact byte formulas and single-component heap deltas across tack, ken, aikit, goinfer, all four in one process (K7), and the 584k kernel checkout, before and after bumping aikit ≥ v1.71.0 | the memory half of K8; decides K17 (`docs/research/contextbench-leann-2026-10-28.md` §5) | P1 |
| K17 | `WatchedIndex` keeps no retained `f32` vectors, recomputing from chunk text when needed | makes `FlatI8` save memory on the watched path tack uses (after K16) | P2 |
| K18 | `bench/contextbench` (`-tags=bench`): retrieval-only (CB1) and optional agent-in-the-loop (CB2) ContextBench harness | outside retrieval benchmark against BM25, grep and LEANN | P1 |
| K19 | `Status` says whether the dense arm is serving, and counts fallbacks to BM25 (today ken's three misalignment guards in `internal/search/corpus.go` only log one) | tack records a fallback as an event, and the cell check voids a ken-arm run whose index fell back, so a hybrid arm cannot quietly run as BM25 (added 2026-11-08, from an outside review) | P1 |

- **ken-mcp moves onto `ken/engine` in the same release**, so the MCP face and the library face cannot drift. ken's
  `TestPublicSurfaceDocumented` pattern extends to the new package. A ken ADR records it ("public engine package;
  ken-mcp is its first client").
- **Not asked:** ranking changes. E1 measures ken as it is; ranking stays ken's own measured work.

**Delivered in ken v1.9.0** (2026-10-16, ken ADR-046; tagged at `2853c7b`):

- **K1:** `engine.Open(ctx, root, Options)` returns a `*Workspace` with `Search`, `SearchMode`, `FindRelated`,
  `Definition`, `References`, `Callers`, `Outline`, `Status` and `Close`. `Options` covers mode, chunker, model
  directory, watch, snapshot, mmap, enrichment (eager or lazy), staged embedding and the dense retriever.
  `ErrStructuralBuilding` and `ErrNoStructuralIndex` tell "not ready yet" from "no index for this repo".
- **K2:** `Hit{File, StartLine, EndLine, Text, Hash, Score, Rank, Gen, BM25Rank, DenseRank}`; `Hash` is the sha256 of
  `Text`, and the per-arm ranks are best effort (0 where an arm did not run or did not find the chunk).
- **K4, the counter half:** `Gen` on every hit and in `Status`, from `WatchedIndex.Generation()`.
- **K6:** `engine.ApproxTokens`.
- ken-mcp now opens its workspaces through `engine.Open`, so the two faces share one path.
- Not re-verified at the tag: ken's full semble NDCG benchmark (the change touches no ranking code).

**Delivered in ken v1.10.0** (2026-10-16, ken ADR-047; tagged at `5795b01`):

- **K9:** `Hit.HeadingPath` (the enclosing headings, outermost first; empty for a non-markdown hit),
  `Workspace.Sections(ctx, path)` (a markdown file's heading-bounded sections in file order: `Section{HeadingPath,
  Level, StartLine, EndLine, ApproxTokens}`, the text before the first heading as a level-0 section), and
  `Workspace.SearchFiles(ctx, query, k, mode, files)` (`SearchMode` restricted to those files). Sections and hits share
  one boundary, so a hit never straddles two of tack's sections.
- **Pinned when P1's instruction-file work starts, not before**; tack stays on v1.9.0 until then. (By then tack was on
  v1.12.1, which carries K9, and step 5 began there on 2026-11-08.)
- **On adoption:** `SearchFiles` over-fetches `min(index size, 5000)` candidates and then filters, so it is exact only
  on repositories of up to 5,000 chunks; measure its latency on goinfer, the largest. A path that is not in the index
  silently returns no hits, so check a file with `Sections` (which errors on an unindexed path) before trusting a
  search over it.
- **Measured 2026-11-08: not exact on goinfer.** goinfer's index is about 80,000 chunks, and 63 of 94 checked answers
  differ from the exact ranking. At k=5, `SearchFiles` returned 87 of 117 exact hits in the root `CLAUDE.md`, and
  2 of 9 and 2 of 11 in the two nested ones (`docs/measurements/searchfiles-exactness-goinfer-2026-11-08.md`). ken's
  route to sections waits for a ken change that makes `SearchFiles` exact at any size.
- **ken v1.13.0 (2026-11-09): exact at any size.** tack pinned it then; the pin is v1.14.0 from 2026-11-10 and v1.19.1 from 2026-11-15 (tack uses no new call; the engine reads no environment variable, ADR-053; search results unchanged). The same check gives 94 of 94 answers exact, and
  ken's route is wired: a user message's best hits in the instruction file bring their sections into that message,
  before the task (`window.Instructions.ForHits`). It is behind `[run] section_search`, default off, until the night
  latency run reads against its registered rule.

**Delivered in ken v1.11.0** (2026-10-22, ken ADR-048; tagged at `5ab3888`). The brief is
`docs/briefs/ken-k10-k15-structural.md`, and ken's note on it is `~/tack-runs/NOTE-from-ken-2026-10-22-k10-k15.md`. The
calibration runs pulled these into P1: none of them used ken, and the stopped runs show what a symbol lookup with spans
would have saved.

- **K10:** `Hit.Text` is the file's lines `StartLine..EndLine`, without the enrichment label, and `Hit.Hash` is its
  sha256, from `Search`, `SearchMode`, `SearchFiles` and `FindRelated`. The stored chunks keep the label, so ranking is
  unchanged.
- **K11:** `DefinitionSite.EndLine`; `OutlineEntry.StartLine` and `EndLine`; `CallSite.Calls` (`Call{Line, Caller}`);
  `Reference.Lines` (calls only); and, for Go, `DocLine`, the first line of the doc comment. All are computed at query
  time.
- **K12:** `Workspace.SymbolAt(ctx, path, line)` gives the symbols whose spans hold the line, innermost first, and
  `ErrFileNotIndexed` for a file the structural index doesn't hold.
- **K13:** `Workspace.Refresh(ctx, changed, deleted)` brings both indexes up to date before it returns, and the watcher
  now updates the structural index too. `Status.StructuralGeneration` counts its versions. A path outside the root gets
  `ErrPathOutsideRoot` before anything is read.
- **K14:** `A.B` is the methods `B` of type `A` and, in Go, a function or type `B` in package `A`. `A.B.C` is, in Go,
  method `C` of type `B` in package `A`. A file holding only a type's methods is no longer one of its definitions.
- **K15:** `Workspace.TestsFor(ctx, symbol, maxDepth)` (Go and Python; `TestSite.Dir` is where to run each test) and
  `Workspace.Callees(ctx, symbol)`.
- **Also in it:**
  - The structural index has its own file-size cap, `engine.Options.StructuralMaxFileBytes`; 0 means 1 MiB. From ken
    v1.14.0 the engine reads no environment variable (ken ADR-053): `KEN_STRUCTURAL_MAX_FILE_BYTES` is read only by
    ken's own binaries, and tack sets the field or leaves the default.
  - Before, it shared enrichment's 64 KiB cap, which left out 24 of goinfer's files at its head. At the task bases that
    hid `decoder.Options` and `decoder.Model.ResidentDecline`.
  - ken-mcp's structural tools now follow edits and show the lines.
- **Checked against the calibration tasks:**
  - The five package-qualified names in the statements resolve.
  - Task 2's `modelBannerFrom` is lines 128–282, and `TestsFor` finds the 12 tests in task 2 that call it.
  - It finds none for task 11, whose test reaches `resolveRepo` through the MCP SDK, as the brief expected.
- **Pinned in tack 2026-10-25** (branch `ken-v1.11-symbols`), with Go 1.27.3, which v1.11.0's `go.mod` requires.
- **On adoption:**
  - call `Refresh` after every edit and write;
  - `Close` the workspace at the end of a run: with `Snapshot` on, `Refresh` defers the snapshot write to `Close`, or
    to the next watcher flush;
  - when `TestsFor` comes back empty, run the edited file's package;
  - `engine.Open` sets no parse budget. One is set only by calling `engine.SetEnrichFileBudget`, once, before the first
    `Open`; `KEN_ENRICH_FILE_BUDGET_MS` is read by ken's own binaries, not the engine (ken v1.14.0, ADR-053).
  - **A parse budget is wall-clock, so it makes an index depend on machine load** (ken's `docs/BENCH.md`,
    "Repeatability"): a file whose parse takes about as long as the budget is indexed with or without its structural
    label by how busy the machine is. `engine.Open` sets none, tack sets none, and a measured run must not set one.
- **What tack does with it** (`internal/kensearch`, `internal/tools/symbol.go`):
  - K10 needs nothing of tack: `search` prints `Hit.Text`, which is now the file's own lines.
  - The `symbol` tool (§6.5, §7.3) shows a definition by name (K11, K14), with its callers, callees or tests on
    request (K11, K15). For tests it prints the `go test -run` command for each package; with none, the definition's
    package.
  - `edit` takes `symbol` in place of `old_string` and replaces that definition (K11). A plain edit's result names the
    symbol the change is in (K12).
  - tack syncs a file before it trusts a span. `kensearch.Searcher.Sync` calls `Refresh` for a file whose content
    differs from the last sync, or, never synced, that was modified after `Open`, since `bash` and the user's editor
    change files ken's index does not follow without the watcher. Every edit and write syncs its file.
  - `Refresh` republishes the whole search index even when the file is unchanged, so `Sync` skips what it can show is
    current. Its cost on goinfer, the largest repository, belongs with K8's records.
  - `Close` already runs when the core closes (`core.Core.Close`).

**Delivered in ken v1.12.0** (2026-10-28, ken ADR-049; tagged at `574b7d9`, `CB1 S53` recorded at `4deeb42`; pinned in
tack 2026-10-28). The brief is `docs/briefs/ken-k16-k18-contextbench-memory.md`, ken's notes are
`~/tack-runs/NOTE-from-ken-2026-10-28-k16-k18.md` and `~/tack-runs/NOTE-from-ken-2026-10-28-cb1-s53.md`, and tack's
measurement record is `docs/measurements/ken-k16-k18-and-cb1-pilot5-2026-10-28.md`:

- **aikit bump (`v1.74.0`):** BM25 postings arena cuts BM25 memory by 17.0%–23.5% across `tack`, `ken`, `aikit`, and
  `goinfer` (`-34.95 MB` on `goinfer`, `-39.56 MB` across all four in one process).
- **K16 (and K7 + the memory half of K8):** `internal/search/index_memory.go` (`-tags=bench`) verifies exact component
  byte formulas within `< 5%` of single-component heap deltas and records full component tables across `tack` (2,003
  chunks), `ken` (4,276), `aikit` (8,582), `goinfer` (197,926), and all four opened in one process (`K7`: 0 duplicate
  heap copies of `model.safetensors` under `MmapModel: true`, vs 15.57 MB under `MmapModel: false`).
- **K17 (ADR-049):** `WatchedIndex` replaces retained `[][]float32` vectors with `denseStore` (`flatStore`,
  `flatI8Store`, `flatBinaryI8Store`) and deterministic on-demand recompute from `Chunk.Text` (bit-identical to index
  time; single-file watch republish 50.3 ms; dense resident memory with `engine.Options.DenseRetriever` set to `"flat-i8"` drops from 1,308 B/chunk to
  260 B/chunk, saving 207.4 MB on `goinfer`).
- **K18 (`bench/contextbench`) & CB1 `S53` (`53` tasks):** At the primary 8,192-token budget across all 53 tasks, ken
  hybrid (`K`) reaches `0.1686` line coverage, `0.2124` symbol coverage, and `0.5209` file coverage (`960.8` tokens to
  first gold line) vs `0.1406` line coverage, `0.1565` symbol coverage, and `0.2853` file coverage (`1,603.2` tokens to
  first gold line) for BM25 (`B`), and `0.0071` line coverage for Grep (`G`). Tree-sitter chunking (`KT`) lifts symbol
  coverage to `0.2539` (`+4.15` pp over `K`). On Go tasks (`N=6`), `K` reaches `0.3036` line coverage and `0.5578` file
  coverage vs `0.0879` and `0.1109` for BM25.

**Still open:** K3 (change events), K5 (symbol bundle), and the latency half of K8 (structural + search latency at repo
scale). K8's structural half has a harness, ken's `tools/k8-structural`, and waits for a quiet night. It is a timed run,
so it holds goinfer's timing lock exclusive, not shared as the brief said.

**How tack uses it.** tack calls only `Open`, the `Workspace` methods and the value types. The escape hatches
(`WatchedIndex()`, `StructuralIfBuilt()`, `Structural()`, `SetReranker`, `SetExtraChunks`) and the aliases into ken's
internal packages are for ken's own binaries; tack does not touch them, so ken stays free to change what sits behind
them. Two consequences of ken's defaults: the tree-sitter chunker is registered by the importing binary (`tackd` must
import it, as `ken` and `ken-mcp` do), and `ModelDir` defaults to `~/.ken/model`, so the app passes the bundled model's
path in `Contents/Resources/` (§11.11). In `[ken]`, `dense_retriever` defaults to `"flat-i8"` for vector modes
(`internal/config.Ken`, `internal/kensearch.Options.DenseRetriever`, K17); when `[ken]` is absent, internal BM25
consumers (`current_symbol`, `summary_retrieve`, `inject_context`, `repo_map`) share one ref-counted BM25 engine per
workspace root (`cmd/tack/bm25.go:bm25Pool`); and the daemon closes cached workspace engines and `@`-completers once no
turn is running and either `[daemon] index_idle` (default `15m`) has elapsed or the workspace directory is gone,
reopening on demand if an existing session prompts again (`internal/core/indexes.go:managedSearcher`, `Core.Tick`).

---

## 13. Changes in goinfer

goinfer is tack's engine, so most of what tack needs already exists (read at `74716eb4b`): `/v1/messages` with tools,
`tool_choice` and `stream`; `/v1/messages/count_tokens`; `/v1/chat/completions`; `/v1/responses`; `/v1/models` with
`context_window`; flags `-addr` (default `127.0.0.1:8080`), `-api-key`, `-allowed-hosts`, `-session-dir`, `-fast-alias`,
and `-admin-socket` (load, unload, cancel, list, halt and resume over a Unix socket); exact prefix reuse in `sessionLRU`;
constrained tool calls with several tools; `serve check`; KV0–KV3 shipped in v0.23.0.

| id | change | why | phase |
|---|---|---|---|
| G1 | `-addr unix:/path` for the API | no TCP port on the Mac; the same user boundary as the admin socket | P0, nice to have |
| G2 | the fit answer as JSON on the admin socket ("could model M load now?") without loading — the banner's `fit:` and `KV plan:` lines | tack's admission (§8.1) | P1 |
| G3 | Messages usage that separates reused-prefix tokens from prefilled ones, with prefill time. Verified 2026-10-16: `/v1/messages` usage has only `input_tokens` and `output_tokens`, while `/v1/responses` already reports `usage.input_tokens_details.cached_tokens` (goinfer `internal/serveapp/responses.go`). The ask is that field on Messages usage (owner, 2026-10-16: tack stays on Messages) | the ledger's reuse column and the P3 rule | P1 |
| G4 | KV7, the disk tier | sessions resumed after a restart start warm | P6, on goinfer's schedule |
| G5 | whatever P6's span-reuse experiments need from the KV manager | research | P6 |
| G6 | a safety net: the night queue stops a tack-facing `goinfer-serve` on nobara if one is still running when the queue starts (tack starts it on demand and never while the timing lock is held, §8.2) | no tack traffic on the GPU during a timed run | P1 |
| G7 | a way to pin a session's KV blocks while its turn is open (or a slot reserved for side jobs), so other requests cannot evict them; verify first what the slot design already guarantees (`docs/briefs/goinfer-g7-side-jobs-and-slot-protection.md`) | side jobs without evicting an open turn (§8.3) | P3 |
| G8 | model download (`pull`) on the admin socket, with progress as JSON events and sha256 verification | the first-run screen (§11.12) | P4 |
| G9 | a release artifact tack can bundle: a darwin/arm64 Metal `goinfer-serve` with a version tack can check at start | one install (§8.1) | P4 |
| G10 | a new user message must not change how earlier turns render on the Qwen3.5/3.6 history rule (today the previous turn's assistant messages drop their empty `<think>` block, and the whole turn is prefilled again: 313 s on nobara); `docs/briefs/goinfer-g10-turn-boundary-reuse.md` | the first request of every question after a turn with tool calls | P1 |

**Dependencies, not asks.** goinfer's Metal prefill work (the open gap its `red-october` doc tracks) is the biggest single
lever on tack's turn time on the Mac. E0's model rows (§15.1) also feed goinfer's own "Picking a model" table, since they
are the same kind of measurement.

## 14. aikit

No changes expected. aikit reaches tack through ken (retrieval, the `encoder` reranker) and through goinfer (kernels).

---

## 15. Evaluation and measurement

The discipline is goinfer's and ken's: pre-registered rules with a parked band; the do-nothing arm as a competitor;
paired differences, not pooled means; comparisons interleaved (A B B A in one session), each cell recording its load
average and free memory, with a cell started under heavy load void; timed runs by day with the expected wall time stated
first, and night only for Mac jobs the fit guard refuses while the owner's apps are open, or jobs over about two hours
(owner, 2026-10-19); one copy of each run; never re-measure an unchanged arm.

**Heavy load** (owner, 2026-10-19), judged on the box doing the timed work at the cell's start: a 1-minute load average
above half its core count (the Mac's 8 cores: 4.0; nobara's 16: 8.0), or less free memory than the fit guard needs for
the cell's load plus 2 GB. A void cell is re-run in its interleaved place and listed in the record, never averaged. A box
that only drives the harness (the Mac, for runs against nobara) records its load and never voids a cell. goinfer's
`docs/measurements/noise-registry.md` §8 states the same rule.

### 15.1 Instruments

- **E0, the model survey (P0, night runs).** For each machine (the Mac on Metal and CPU; nobara on CUDA), each candidate
  checkpoint (§8.4) on goinfer, and the same weights on Ollama for reference: whether goinfer's fit plan admits it; its
  `serve check` rows; a 20-task tool-use smoke set built from tack's own tool schemas; time to first token at 4k, 8k and
  16k prompts, cold and with the prefix reused; decode tokens per second; peak footprint. It follows goinfer's
  measurement rules: models read from `~/models` on the measuring machine, timed runs at night under the timing lock, one
  timed run per box. Output: the default model per machine, the window tack plans for, and the registry rows (§6.4).
- **E1, the task suite.**
  - *Tasks:* 60 mined from goinfer, aikit and ken history — commits whose named tests fail on the parent and pass on the
    commit (D13 may double the count). The statement is written as an issue: what is wrong or wanted, and the interface
    the tests call (function names, flags, files), but not the fix. The owner reviews each for leakage.
  - *Sized for a local model.* Difficulty is chosen so the pilot's pass rate for A0 falls between about 20% and 80%;
    outside that band a comparison has no power. With a 7B model that likely means small, test-driven changes: one
    function, one bug, named tests.
  - *No way to see the answer.* Each task repo is built by fetching only the parent commit and its ancestors into a fresh
    repository, so no later commit is reachable, `git log --all` included. Web tools are off in every arm.
  - *An oracle that cannot pass by skipping.* The commit's named tests are applied after the run and read from
    `go test -json`; each must report `pass`. A skip fails the task, by the owner's rule that a skip is not a pass.
  - *Arms:* **A0** opencode on the same model and server — the established local agent, at a pinned version with its own
    clean configuration; **A0k** A0 with ken-mcp attached; **A1** tack with `grep` and `read` only — the do-nothing arm
    for ken; **A2** tack with ken's tools; **A3** A2 plus auto-context. Reported only: A3 on Ollama with the same
    weights, which shows what goinfer's constrained calls and prefix reuse add. A0 and A0k see each repo's instruction
    files unmodified, as a user's setup would: goinfer's 11,000-token `CLAUDE.md` with opencode's own tool schemas may
    not fit a 16k window, and that is part of the gap §2.2 describes. A run that overflows the window or compacts away
    its instructions is recorded as what happened, and every result is broken down per repo, so goinfer's tasks cannot
    hide the others. A0 and A0k need nothing from tack but the
    eval runner, so a small A0-against-A0k pilot runs in P0: a first read on whether ken helps a local agent on real
    tasks, before tack exists. It informs; it decides nothing.
  - *Runs:* a fixed number per task per arm, set before the run from the pilot's variance (two by default). No runs are
    added after seeing results.
  - *Metrics:* pass (the oracle tests); **capped time** (owner's pick) as the primary efficiency metric: each run's wall
    time, with every failed run counted as the full registered cap however early it stopped (PAR-1, the convention in
    solver benchmarks). A run that gives up after 15 seconds therefore cannot look faster than one that worked for six
    minutes, and every task keeps its pair. Reported beside it: the paired time ratio on the tasks both arms solved;
    prompt, reused, prefilled and output tokens; time to first token per turn; decode rate;
    tool calls; malformed tool calls per hundred; violations of the repo's instruction file, from a per-repo checklist
    the owner writes; subagents; peak memory and memory-pressure events. For the context arms also: whether the files the
    oracle's diff touches entered the window and when (retrieval recall at the edit site), and the share of window tokens
    never referred to again.
  - *Analysis:* per task, paired against the reference arm across all tasks, with bootstrap intervals over tasks for the
    pass-rate difference and for the ratio of mean capped times. Compared arms run in the same window on the same build and
    the same machine. A1 is tack's own loop and changes between phases, so it is re-run at every decision point rather
    than reused.
- **E2:** the owner rates 60 samples per small job (titles, commit messages). A job ships if the one-sided 95% lower
  bound on the share rated acceptable is at least 80%, which at 60 samples means about 54 or more.
- **Tier 0, seconds, every change:** unit tests; protocol fixtures on both sides; the loop replayed from cassettes
  (recorded server streams, deterministic); ledger invariants (each live item counted once; counts exact on goinfer
  cassettes, estimates inside their bands elsewhere); permission tables, including adversarial compound commands; a
  sandbox-profile compile check; compaction invariants; the fixed-prompt budget (a test fails if tack's system prompt
  plus tool schemas pass it).
- **Tier 1, minutes, by day:** one live smoke task on a tiny repo against the smallest agent-capable model, and only
  when model-server code changed.
- **Tier 2, by day by default:** E0 and E1, holding the machine's timing lock, through a queue on the pattern of
  goinfer's `night.py`, written in Go, where one runs. Night is only for a Mac job the fit guard refuses while the
  owner's apps are open, or a job over about two hours (owner, 2026-10-19).

### 15.2 Machine time

E1 at 60 tasks × 5 arms × 2 runs is 600 agent runs. *Placeholder, to be replaced by the pilot:* 5–10 minutes a run on
nobara's 7B, so 50–100 hours: roughly 7–14 nights on one box at goinfer's three-hour job cap and 06:30 cut-off. Hence:

- a 10-task pilot first, to measure minutes per run and the variance the margins need;
- a wall-time cap per run, registered;
- results keyed by commit, model, server, task and arm, and an unchanged arm is never re-run;
- the runner refuses to queue more than the registered nights (D10).

### 15.3 Registered decisions (*proposed*; each is committed before its run)

**Power first.** At 60 tasks a paired pass-rate interval is roughly ±10 percentage points wide. A margin equal to that
half-width passes an arm that is truly equal only about half the time — the trap goinfer's L1 prefill gate fell into
when its thresholds turned out to have no resolving power (goinfer `docs/completed/task-prefill-gap.md` §3.2). For 80%
power the margin has to be about 2.5 standard errors: roughly 14 points at 60 tasks, or about 10 at 120. Which to buy
is D13, decided from the pilot's variance. **Capped time carries the decisions; pass rate is the guardrail**,
at that margin *m*. Each rule names one primary comparison, and the number of runs is fixed before it starts.

- **P1 exit — the P1 screen, and the owner's week of real use.** The screen is A1 against A0 on the first 20 tasks, one run per arm
  (`docs/measurements/e1-full-run-p1-rule-registration-2026-11-16.md`, amended 2026-11-18 at Francis's choice of two hours of machine time):
  the lower bound of the pass-rate interval ≥ −m, with m about 29 points (2.5 standard errors at 20 tasks). **It rules out a gap over
  about 29 points between A1 and A0. It does not establish competence at 14 points**, the margin this bullet named for 60 tasks with 2
  runs; the owner's week of real use is what speaks to that. A miss fixes the loop and runs the screen once more; a second miss stops P2
  until the owner decides. The 60-task continuation (m near 17) is a separate registration the owner may buy.

- **P2 exit — the context bet.** Primary: A3 against A1, run in the same window (A2 is reported, not decided on). Pass
  rate non-inferior at −m, and a ratio of mean capped times with a point estimate ≤ 0.80 and an interval whose upper
  bound is ≤ 0.95 → ship as default. A point estimate ≤ 0.95 that misses that → parked: keep it opt-in and re-test after
  the ken changes. A point estimate above 0.95, or a pass rate that is not non-inferior → the bet failed on this task
  mix: record it, keep ken's tools opt-in, revisit the thesis.
- **P3 exit — fast turns, no swap.** On the E1 transcripts: a reuse share at or above the registered target (§7.2); time
  to first token for a turn whose new tail is under 2,000 tokens at or under the target E0 sets for each machine; and,
  on the Mac with the scripted day load running, the memory guard never past *warning*, with the goinfer child's
  footprint inside its plan.

---

## 16. Phases

Sizes are calendar weeks at a steady pace with Claude sessions doing most of the typing. goinfer's pace suggests they may
run faster; the app's review loop is the part more agent throughput does not compress.

| phase | scope | size | exit | droppable |
|---|---|---|---|---|
| **P0** foundations | repo, CI, protocol types and fixtures, Swift generator stub, store; the goinfer server adapter, supervisor and remote connection; cassettes; `tack run` for read-only questions on a local model; ken K1–K2 (in ken); **E0** at night; the A0-against-A0k pilot | 2–3 wk | E0 and the pilot recorded; `tack run` answers a question about ken from cassettes in CI | no |
| **P1** daily-driver CLI | the tools except `symbol` and `web_fetch` (P5; the network stays fully denied in P1); permissions and sandbox; ken in-process; instruction files with the fixed-prompt budget and sections (K9); compaction; checkpoints; subagents; TUI; daemon with auto-spawn; budgets and halt; usage table; the OpenAI-compatible adapter; goinfer G2, G3, G6; E1 pilot, then the A0-against-A1 P1 screen | 5–7 wk | the owner uses it for a week of real work; the P1 screen passes (§15.3: it rules out a gap over about 29 points, not a gap over 14) | no |
| **P2** context engine | ken K3–K8 (in ken); the ledger; staleness; `symbol`; auto-context; prefix-aware assembly measured; TUI inspector; transcripts corpus | 4–6 wk | the P2 rule: ship, park or fail | a fail parks features, not the product |
| **P3** fast turns, no swap | reuse tuning and residency; the small jobs with their gates; admission and the memory guard on the Mac; the nobara server hardened | 3–4 wk | the P3 rule plus E2 | yes |
| **P4** macOS app | §11.1–§11.7, the notifications of §11.8, §11.9, §11.10; signed and notarized from the first build | 6–8 wk | the owner uses the app as primary for a week; §11.9 budgets met | — |
| **P5** polish and distribution | `web_fetch` and the per-domain network proxy (§6.6); one-spawn sandbox grants for approvals (§6.6); the menu bar extra and quick prompt (§11.8); Sparkle, DMG and the cask (§11.11); worktree-parallel sessions; MCP client and hooks, behind the repo trust step; ACP adapter | 3–4 wk | a clean-machine install run with nothing else installed, through first-run model download to a first turn (a cold-user protocol like goinfer's); the update path exercised | parts |
| **P6** research | exact-prefix measurements on goinfer's KV tiers; approximate span reuse behind fidelity gates | open | its own pre-registration | yes |

Through P5 that is roughly 23–32 weeks. **Worktree-parallel sessions** — each session in its own `git worktree`, merged
back through the Changes tab, as the Codex app does — sit in P5 but can move earlier if one writing session per workspace
chafes. On one local model, parallel sessions share one decoder, so worktrees buy isolation more than speed (`N = 2–3`
active worktrees, not `10`). Cross-worktree `ken` index sharing waits for P5 behind a 1-screen memory gate at `N = 1, 2,
3` active `flat-i8` worktrees of `goinfer`: any shared-base + dirty-file overlay in `ken/engine` must save resident
memory already at `N = 2` (avoiding retention overhead that loses at low checkout counts) and keep single-file `Refresh`
under `2,000 ms`.

### 16.1 Where the build stands (2026-12-23)

Read from the tree on 2026-12-23, row by row (earlier readings were on 2026-11-09, 2026-11-21 and 2026-11-30). "Behind
a setting" means built, off by default in `config.toml`'s `[run]`, and not adopted by a screen unless the row says so.
`docs/design/p1-notes.md` has each step's detail.

| area | built | behind a setting | not built |
|---|---|---|---|
| protocol, store (§6.2, §9) | event log, blobs, JSON-RPC types, Swift generator, fixtures; `session/new`, `session/subscribe`, `session/prompt`, `session/steer`, `session/followup`, `session/cancel`, `session/fork`, `session/setMode`, `session/release`, `session/rewind`, `session/list`, `permission/respond`, `workspace/complete`, `workspace/trust`, `daemon/status`, `daemon/shutdown`, `usage/summary`, `session/trace` | — | the rest of §9.2's methods |
| daemon (§6.1) | lock, socket, peer check, client token, auto-spawn, crash recovery, drain, config-change detection (`config_stale`), workspace index idle close (`[daemon] index_idle`), LaunchAgent `tack daemon install|uninstall`, `tack daemon logs`, `tack doctor` | — | systemd user-unit install on Linux |
| model servers (§6.4, §8) | goinfer client and supervised child, admission by `fit` (G2) and a memory-pressure check before a load, the run-time memory guard (the model unloads at *critical* pressure) with remote fallback, the OpenAI-compatible adapter, optional `ctx` fallback window on `goinfer-remote` and `openai-remote` (ADR-014), main-model thinking-off summarization fallback when no `-fast` alias is listed (ADR-014), `tack serve` on-demand front holding goinfer's timing lock shared and yielding to timed runs | — | the model registry; roles beyond `main` and the summarizer's alias |
| loop (§6.3) | turns, the four modes, mid-turn steering (`session/steer`) and queued follow-ups (`session/followup`), named profiles (`bundle-v1` for in-process tasks, `interactive-v1` for daemon sessions, `none`; ADR-013), `[[verify]]` (`commands` and `build`) and non-Go verification (`pytest`, `npm`/`pnpm test`, `cargo build`/`test`, `make test`), budgets, halt, the `done` report on tests, the pre-send window check | `bundle-v1` (adopted, §12.25): `fit_window`, `stop_repeats`, `result_notes`, `instructions_head`, `refuse_duplicate_edits`, `verify_done`, `edit_tolerances`; `interactive-v1` adds `lean_results`, `mask_observations`, `summarize`, `history`, `summary_in_context` (plus `max_tokens = 4096`, `fit_reply_tokens = 2048`); opt-in: `preflight`, `code_mode`, `code_mode_hint`, `subagents`, `best_of`, `build_after_edit`, `restate_task`, `edit_messages`, `no_instructions`, `keep_error_lines`, `stop_cycles`, `budget_warning` | `[run] handoff` (stopped 2026-11-30 after gate 0 and tier 1; `docs/measurements/e1-handoff-tier1-2026-11-30.md`) |
| tools (§6.5) | `read`, `glob`, `grep`, `edit`, `write`, `bash`, `search`, `symbol`, `done`; `read_output` and `todo` enabled in `interactive-v1` while `bundle-v1` stays frozen (ADR-014); `task` with `subagents`; `run_script` (Starlark) with `code_mode` | `edit_lines`, `current_symbol`, `recently_changed`, `find_related`, `lean_results`, `history`, `death_notes`, `code_mode` | `ask_user` stays off until attended question UI exists (ADR-014); `web_fetch`, MCP tools (P5) |
| permissions and sandbox (§6.6) | modes, rules on parsed commands, `tackd shell` with its run-time check, the Seatbelt profile (strict `(deny network*)` including loopback, toolchain read roots and `$TMPDIR` caches, `[tack sandbox note]` denial attribution; ADR-014) with escape tests, the read allowlist, `go.work` `GOWORK=off` scoping, the always-ask guard (frozen), redaction, control-character and invisible-Unicode escaping, the short environment for commands, the prompt-text scan, the tripwire (`[guard] tripwire_threshold`), repo trust for `.tack/config.toml` (`[commands] env`, `[session] max_mode`) and verified linked `git worktree` roots | — | one-spawn grants and the network proxy (P5); trusted hooks and MCP servers (P5) |
| checkpoints (§6.8) | shadow-repository snapshots before `bash`, edit and write pre-images, `tack rewind` restoring files and forking the conversation | `snapshots` (on by default) | — |
| instructions (§6.7) | head and sections of instruction files (`AGENTS.md`, `CLAUDE.md`, `CONTEXT.md`) | `knowledge` (ADR-007), `section_search` | memory pins on code hashes; dreaming; skills, hooks, slash commands |
| context (§7) | — | turn-1 injection (`inject_context`), the repo map (`repo_map`), masking (`mask_observations`, `compact_at_cliff`, `widen_repeats`), summarizing and re-retrieval (`summarize`, `summary_statements`, `summary_in_context`, `summary_retrieve`) | the ledger and inspector; staleness (ken K3 is open); auto-context's modes; pinning what faults; the dead-weight trigger |
| CLI and TUI (§10) | `tack run`, `fix`, `daemon` (`run\|start\|stop\|status\|logs\|install\|uninstall`, `--fake`), `serve`, `halt`, `resume`, `rewind`, `trust`, `sessions` (`list\|show\|attach\|fork\|export`), `servers` (`list\|add\|remove\|set-main`), `models` (`list`), `trace`, `usage`, `doctor`, `eval`; the TUI (`internal/tui`, `tack` on a terminal) with inline approvals (`a`, `s`, `d`, `e`, guarded by the 1 s wait and by a non-empty composer; ADR-009, ADR-014), `Esc` to cancel, `Ctrl+C` clearing a draft or cancelling a running turn before exiting (ADR-014), `Enter` during a run to queue a follow-up and `Ctrl-S` to steer (`/steer`, `/send`, `/drop`), `@` path completion, `Shift+Tab` to change mode (`auto` asks first), multi-line composer, start picker (ADR-011), `/` command popup, and todos, changes and inspector panes | — | `/sessions` (opening the picker while a session is on screen); `tack ctx`, `tack models load\|unload`, `tack acp` |
| clients (§9.4, §11) | generated Swift protocol types | — | `internal/render`, `internal/acp`, the macOS app |
| evaluation (§15) | E0, the E1 pilot and calibration runners (the pilot's `-screen` runs the P1 screen's two arms on one server), the task miner, `calreport`, the replay tools, `tools/p1screen`, `tools/macsoak` | — | the P1 screen's record (ran 2026-11-29 night; record and read not yet written) |

**What the measurements have changed since the draft** (the records are in `docs/measurements/`; §0, §2.3 and §8.4 are
not yet rewritten for them; `proposal-design-review-2026-11-09.md` proposes how). The owner decided on 2026-11-30
that the next ADR centers the design on the 35B and states the Mac tiers, and that it is written after the handoff's
screen reads or after the handoff stops:
- Qwen2.5-7B, the draft's one working configuration, passed 0 of 20 pilot runs (R13).
- Qwen3-8B at 16k passes 9 of 168 calibration runs without the bundle and 26 of 168 with it.
- Qwen3.6-35B-A3B at 16k on nobara passes 12 of 36 with the bundle, and 13 of 36 at 32k. It is the model the C8 to C12
  screens run on.

---

## 17. Risks

| id | risk | likelihood | impact | mitigation |
|---|---|---|---|---|
| R1 | local models are not capable enough on the owner's hardware for real tasks in his repos | high | high | E0 before building; tasks sized to the model; ken's precise context; nobara's GPU; goinfer's model work; claims limited to what E1 measures |
| R2 | the context bet does not move time or pass rate | medium | high | the P2 rule decides; ken's gains still reach other agents through ken-mcp |
| R3 | other agents ship the same features first (worktrees and review exist in Codex's app; Augment sells context) | high | medium | compete on local, open, inspectable, measured and small-window; do not race on breadth |
| R4 | prefill on the Mac (goinfer's Metal prefill gap) makes turns slow | high | medium | prefix reuse; the model on nobara; goinfer's Metal prefill work |
| R5 | memory on a 16 GB Mac: Xcode, a browser, tack, ken indexes and a model | high | medium | the model on nobara by default; admission by goinfer's own plan; unload on idle; the memory-pressure guard |
| R6 | `sandbox-exec` breaks or disappears in a macOS update, or the profile has a hole | low–medium | high | a deny-by-default profile; escape tests from the day-loop checker on a Mac and on macOS CI runners (launching through `open` and `launchctl`, mounting, reaching tack's socket, writing hooks and caches); a fallback where every shell command asks |
| R7 | Swift and UI review load on a backend owner | medium | medium | thin clients; a fake daemon and previews; screenshot review through computer use |
| R8 | scope creep: TUI, app, Qt, ACP, research | high | medium | phase gates; droppable phases; no Qt before P5 |
| R9 | prompt injection through retrieved content leads to a harmful command | medium | high | content never changes permissions; tack's controls and the config paths that run later are out of the sandbox's reach; network off by default; a repo's own config needs the owner's trust; halt |
| R10 | chat-template and tool-format differences across model families and servers | high | low–medium | goinfer first-class; per-server capability flags; cassette tests per server and model family |
| R11 | a 16k window is too small for real work in the owner's repos, even with ken | medium | high | the fixed-prompt budget; instruction files by section; routine compaction; E1 measures it; larger windows where memory allows (nobara's card refuses a 7B beyond about 20k) |
| R12 | the one-install promise fails on 16 GB Macs: no agent-capable model fits beside the owner's other apps | high | high | E0 on Metal before the app; memory-tiered model offers on first run; a plain message and the remote-server path where nothing fits; goinfer's never-swap and paging work |
| R13 | the models that fit the owner's hardware do not make agentic edits, even with working tool calls. **Observed:** E1 pilot re-run 2026-10-17, Qwen2.5-7B-Instruct on nobara: 0 of 20; every call parsed and ran, yet 13 runs answered in prose instead of editing, 5 edited the wrong thing and 2 looped (`docs/measurements/e1-pilot-2026-10-17.md`) | high | high | coder-tuned models (an E0 amendment adds coder-tuned 7–8B models with a fit check first); tack's loop treats "answered instead of editing" on an edit task as a failure, not an end; hardware with room for a larger model |

### 17.1 Loop candidates after C8 (R13's mitigations; Francis, 2026-10-30)

C8 put Qwen3.6-35B-A3B on the calibration set (`docs/measurements/e1-calibration-c8-qwen36-2026-10-30.md`). Its figures
here are as of 17:00 PDT, before the 32k arm ended.
- At 16,384, 7 of 9 runs passed (tasks 11 and 10 at 3/3, task 1 at 1/3).
- At 32,768, the first 18 runs passed 5 (task 12 at 3/3, tasks 1 and 3 at 1/3, tasks 2, 5 and 6 at 0/3).

Three patterns are what the candidates below aim at:
- **The runs read until the window is full, at either size.** Most 32k failures stopped at 31–33k tokens: prompt too
  long, `window_full`, or a repeat loop near the top. The 16k failures stopped at 14.7–16.5k.
- **Repeat loops with no edit.** Runs stopped by `stop_repeats` before editing anything.
- **Harder tasks pass about one run in three.**

The candidates, cheapest first. Each would be a `[run]` setting, off by default, registered as a screen in the
calibration pre-registration (C9) before it runs.

| # | candidate | cost | what it does | the C8 evidence it targets |
|---|---|---|---|---|
| 1 | failing test first | S | before turn 1, the harness runs the task's named test and puts its output (failing assertion, stack trace) in the first message, beside ken's top hits | runs explore until the window fills before finding the code; pairs with `inject_context` (calibration §13.1) |
| 2 | observation masking | S–M | keep only the latest read of each file; older reads and long command output become a one-line stub ("read server.go 1–200 at request 4") | the window fills with stale reads at 16k and 32k alike. Published agent research reports masking about as good as summarizing, and cheaper; the citation goes with its registration |
| 3 | a harness-kept notes block | M | a short structured block at the top of each request (task, findings, files ruled out, plan), kept by the harness from the model's own short notes, and surviving masking | repeat loops: the model re-reads what it has already ruled out |
| 4 | restart from notes, not stop | M | on `stop_repeats` or a nearly full window, start a fresh conversation with the task and the notes block instead of ending the run | runs that end on `repeat_loop` or a full window with no edit |
| 5 | best of N, with the task's test as verifier | M (wall time) | k independent attempts (fresh context, a different seed), keeping the first that passes the task's own named test | harder tasks at about 1/3 a run: 3 independent attempts would give about 70%. A screen reports the per-attempt rate and any-of-k, and the verifier is only the named test a user would have |
| 6 | a plan turn before edits | S | one short "write your plan" turn, then execution | exploration without a plan, ending in loops |

**Candidate 1 as built is a command, not a `[run]` setting** (`cmd/tack/fix.go:fixCmd`; proposal-design-review-2026-11-09
§6, feature 2). `tack fix [-task TEXT] "<test command>"`:
- **Before the session.** The test, which must be one command running one program, is run in the sandbox. If it passes,
  or runs no test (a `-run` that matches nothing), tack says so and stops.
- **The first message.** Otherwise the session starts in auto mode. Its first message carries the task, the test and the
  test's failing output (about 6 KiB at most, start and end kept). ken's hits come through `inject_context`'s path,
  which searches with that message. `tack fix` turns that injection on whatever `[run]` says, so a fix run is not the
  same arm as a `tack run` with the same config.
- **`done`'s check** (`loop.Config.FixTest`). After a change, `done` is refused until a call has run the named test since
  (`loop.RunsTest`). A call counts when it runs the same program with the test's arguments in order and adds no flag
  that changes what runs:
  - for go test, a second `-run`, `-skip`, `-list`, `-exec`, `-c`, `-tags`, `-args` or `-count=0`;
  - for pytest, `-k`, `-m`, `-o`/`--override-ini`, `-p`, `--deselect`, `--collect-only`, `--lf`, `--sw`/`--stepwise`,
    `--ignore`, `--noconftest` or `--confcutdir`, in attached short (`-kEXPR`) and abbreviated long (`--desel`)
    spellings too.

  `done` then says whether that run passed. The check does not follow a `cd`, so it is a report.
- **The verdict.** After the session tack runs the test again. A pass needs exit 0, some test run (go test's
  `[no tests to run]` counts only when no package ran one) and not only skips. Go test reports skips only with `-v`, so
  without it a skip-only run reads as a pass; the snapshot below still refuses a skip the change added. A test that only
  skips before the session stops `tack fix` as one that runs nothing does.
  - tack also compares the workspace's test files with what they were before the session (`loop.SnapshotTests`), along
    with pytest's `conftest.py` and settings files (`pytest.ini`, `pyproject.toml`, `setup.cfg`, `tox.ini`).
  - Any of these makes the run no pass:
    - a named test removed, renamed (even to a name the pattern still matches), skipped or changed in its body;
    - any test file added, deleted or edited in a directory that held a named test, or held a test file too large to
      read, which may hold one (a new `TestMain` can pass the package without running it);
    - any change to `conftest.py` or a pytest settings file;
    - any change to a test file too large to read (over 1 MiB, or past 64 MiB read in all), which is compared by its
      digest.
  - The named tests come from go test's `-run` and from pytest node ids that name a test function, by pytest's default
    naming. A file path, a class node id, `-k`, or any other runner names every test.
  - Other edits to test files are listed beside the verdict.
  - The exit code is 0 for a pass; otherwise it is the session's own code when that was not 0, else 10.
- **With `best_of`**, an attempt counts only by its changes to files that are neither tests nor pytest's `conftest.py`
  and settings files. The first attempt whose such change makes the named test pass, unchanged, is kept.

It is not an eval arm. It does not yet hand off to `[run] handoff`.

**A worked example, from the tier-0 tests' behavior (`cmd/tack/fix_test.go`); not a real run, so no output is quoted.**
In a Go module where `TestA` in `pkg/a_test.go` fails, `tack fix "go test -run TestA ./pkg"` runs the test first and
sees exit 1. The first message is `This test fails: go test -run TestA ./pkg (run from the repository root). Find the
cause in the code it exercises and fix it, then run the test and call done.` followed by the failing output in a fenced
block.
- Suppose the model edits `pkg/a.go` and calls `done` without running the test. `done` is refused (`done refused: the
  test this task fixes has not run since your change at call N … Run go test -run TestA ./pkg, as its own command, then
  call done.`).
- A `go build ./...` does not lift that refusal; `go test -v -run TestA ./pkg` does.
- After the session tack runs the test once more and exits 0 with `tack fix: go test -run TestA ./pkg passes now`.
- If the model had instead weakened `TestA`'s assertion or added `t.Skip()`, the verdict would be `the change touched
  the named test (changed TestA in pkg/a_test.go)`, and the exit code 10.

For pytest the named test is a node id: `tack fix "pytest tests/test_m.py::test_x"` names `test_x`. A
`@pytest.mark.skip` on `test_x` makes the run no pass, and so does an edit to `test_y` in the same file or to a test
file beside it in `tests/`, or a change to a `conftest.py` or `pytest.ini`. An edit to a test file in another directory is reported beside the
verdict. A summary of only skips (`1 skipped`) is no pass either.

Costs: S is about a day of product code with tier-0 tests; M is several days. A candidate's screen states its own
wall time.

---

## 18. Linux and Qt, later

Designed in now: thin clients; a transport-agnostic protocol; `internal/daemon` with a systemd user-unit path beside
launchd; a sandbox interface with a Seatbelt implementation now and bubblewrap or Landlock later (looprig's sandbox is
the reference design, below); a generator that can gain a C++ emitter when `apps/linux/` starts (or the Qt app reads
JSON through generated accessors). Qt 6 is the native toolkit on nobara's KDE Plasma desktop. The Linux daemon is useful
before any Linux GUI exists: the CLI and TUI run on nobara from P1, next to its GPU.

**The Linux sandbox: start from looprig's** (noted 2026-11-02; `github.com/looprig/sandbox`, Apache-2.0, pure Go).
- It enforces on Linux with namespaces, Landlock, seccomp and nftables, a ladder of strengths, and fails closed when a
  machine supports none of them.
- It reports what the chosen backend actually enforces on that machine, rather than what the profile asked for. tack's
  escape tests would check that report.
- **Against depending on it:** one maintainer, about four months old, no push since 2026-10-16. Its Linux side does not
  yet enforce host-scoped network access.
- **Decided when the Linux daemon needs a sandbox:** depend on it if it is maintained by then; otherwise follow its
  design in `internal/sandbox`.

**An alternative to try first: MyGo** (noted 2026-10-23; `github.com/egoist/mygo`, MIT). It is a Go framework for desktop
apps on macOS, Windows and Linux. A window shows either a web page in the system's web view (WebKitGTK on Linux) or
native widgets written in Go and drawn on the GPU.

- **For it:**
  - The Linux client would be written in Go and import `internal/proto` directly, so it would need neither a C++
    emitter nor copied headers (§4).
  - Its web-page mode suits the transcript (rich text, code, diffs, folding, scrolling), and the mocks in
    `docs/design/mocks/` are already HTML.
  - The same page would run on Windows if Windows ever comes into scope (§19).
- **Against it, as of 2026-10-23:**
  - It is four weeks old: first commit 2026-09-26, v0.6.3, with releases almost daily. Nearly all of it is one
    maintainer's work, so expect the API to keep changing.
  - Its native widgets don't look like KDE's, and KDE is why Qt was chosen.
  - "No cgo" still means loading the system's libraries at run time (WebKitGTK and OpenGL, through purego).
  - Its screen-reader support, and how it runs under Wayland on nobara, are unverified.
- **Decided when `apps/linux/` starts, not before** (no Qt before P5, R8 in §17). The trial takes about a day on nobara:
  - build the finished-run mock in MyGo's web-page mode, fed by a recorded session;
  - check scrolling, typing through an input method, a screen reader, Wayland and memory use;
  - scrolling is pass or fail by itself: a long transcript with diffs must scroll smoothly on nobara's WebKitGTK;
  - if it passes, the Linux app uses MyGo; if not, try MIQT (below), and failing that, Qt 6 in C++.

**The fallback: Qt through MIQT** (noted 2026-12-10; `github.com/mappu/miqt`). It is a Go binding to Qt.

- **For it:** real Qt widgets, so it looks native on KDE, and a Go client that imports `internal/proto` directly, with no
  C++ emitter or copied headers.
- **Against it:** it needs cgo and Qt 6 at run time. The no-cgo rule is the daemon's, and the client is a separate
  program, but its build leaves the pinned no-cgo path.
- **One outside comparison** (justinfx.com/2026/11/10/go-gui-five-ways, one person's runs on macOS): MIQT had the most
  native widgets, a slower toolchain and clean builds of about 2 minutes; its large table stuttered until the data
  feeding was reworked. The same write-up found WebKit scrolling much worse than Chrome in a web-page app, though it
  did not time WebKitGTK.

## 19. Not in scope for v1

Hosted models of any kind, iOS and iPadOS (a phone companion for approvals is the obvious next step once the remote
transport exists), Windows, cloud runners, multi-user daemons, team sync, an editor, model training, telemetry, the Mac
App Store.

---

## Appendix A — protocol examples

```json
→ {"jsonrpc":"2.0","id":1,"method":"initialize","params":{"client":{"name":"tack-macos","version":"0.1.0"},"protocol":1,"token":"…"}}
← {"jsonrpc":"2.0","id":1,"result":{"daemon":{"version":"0.1.0"},"protocol":1,"capabilities":{"ken":"engine","servers":["goinfer@nobara"]}}}

→ {"jsonrpc":"2.0","id":2,"method":"session/new","params":{"workspace":"~/tmcode/ken","model":"main","mode":"ask"}}
← {"jsonrpc":"2.0","id":2,"result":{"session":"s_01JA…"}}

→ {"jsonrpc":"2.0","id":3,"method":"session/subscribe","params":{"session":"s_01JA…","from_seq":0}}
→ {"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"session":"s_01JA…","content":[{"type":"text","text":"Why does the watch flush fire twice on a rename?"}]}}

← {"jsonrpc":"2.0","method":"session/event","params":{"session":"s_01JA…","event":{"seq":7,"type":"tool.call","payload":{"id":"tu_1","name":"search","input":{"query":"watch flush rename","k":8}}}}}
← {"jsonrpc":"2.0","method":"session/event","params":{"session":"s_01JA…","event":{"seq":12,"type":"permission.requested","payload":{"request":"p_3","tool":"bash","command":"go test ./internal/search/ -run TestWatch","parsed":[["/usr/local/go/bin/go","test","./internal/search/","-run","TestWatch"]],"asked_because":"no rule allows go test","sandbox":"workspace write, network off"}}}}
→ {"jsonrpc":"2.0","id":5,"method":"permission/respond","params":{"request":"p_3","decision":"allow","scope":"session"}}

← {"jsonrpc":"2.0","method":"session/event","params":{"session":"s_01JA…","event":{"seq":19,"type":"usage","payload":{"request":3,"server":"goinfer@nobara","prompt":11240,"reused":9860,"prefilled":1380,"output":212,"prefill_ms":2140,"decode_tps":41.2}}}}
```

## Appendix B — event types

| type | persisted | payload |
|---|---|---|
| `session.created` | yes (fsync), always the first | workspace (resolved), model, mode: enough to reopen the session from its log |
| `model.status` | no (live only) | server, state (loading, ready), message such as "loading model on nobara": the status line |
| `user.message` | yes | content blocks, attachments |
| `context.assembled` | yes | composition by kind, items added, items now stale |
| `request.sent` | yes | server, model, request seq, the prompt's estimated tokens (display only; §10), the request body's exact size in bytes (`bytes`, when the server says it; logs from before 2026-12-01 lack it) |
| `assistant.delta` | no (live only) | raw text for the open block |
| `assistant.block` | no (live only; folded into `assistant.message`) | one parsed block |
| `assistant.message` | yes | the model's exact raw content blocks, thinking included; rendered blocks are derived, not stored here |
| `tool.call` | yes | id, name, input |
| `permission.requested` | yes | request id, tool, command, parsed form, reason asked, sandbox state |
| `permission.resolved` | yes | decision, scope, rule added |
| `tool.started` | yes (fsync) | id, process info |
| `tool.output` | chunked to the blob store | stream, bytes |
| `tool.finished` | yes | exit status, truncation, blob handle, diff hunks |
| `checkpoint` | yes | files and pre-image hashes, or a snapshot id |
| `mode.changed` | yes (fsync) | mode, by (`user`, or `system` for a change that could not be applied and was undone) |
| `compaction` | yes | before and after composition, summary blobs |
| `usage` | yes | server, prompt tokens, reused, prefilled, output, prefill time, decode rate |
| `budget.exceeded` | yes | which budget, the value |
| `budget.warning` | yes | which budget, its limit and value, the text the model was told |
| `turn.end` | yes (fsync) | stop reason |
| `error` | yes | class, message, retry state |
| `session.forked` | yes | child id, at seq |
| `user.steer` | yes | the text queued mid-turn |
| `session.mode_changed`, `session.model_changed` | yes | old and new value, which client changed it |
| `context.pinned`, `context.excluded`, `context.evicted` | yes | the item; for an eviction, the tokens re-prefilled |
| `cache.broken` | yes | cause (tools, system prompt, thinking, image, model, eviction, compaction, residency), tokens re-prefilled |
| `repo.trusted` | yes | workspace; what was trusted (hooks, MCP servers, config) |
| `daemon.halted`, `daemon.resumed` | yes, in every running session's log | which client, and whether by command or `HALT` file |
| `daemon.halt_refused` | yes, in the session's log | why the sweep killed nothing, and the processes it listed |

---

## Sources

**Local trees, read 2026-10-16**

- ken `611e12c`: `README.md`, `CLAUDE.md`, `docs/BENCH.md`, `docs/internal/DECISIONS.md` (ADR list),
  `internal/search/index.go`, `internal/search/notify.go`, `internal/structural`, `mcp/server.go`,
  `mcp/token_budget.go`, `mcp/match_explain.go`, `mcp/confine.go`.
- goinfer `74716eb4b`: `README.md`, `CLAUDE.md`, `internal/serveapp/anthropic.go`, `internal/serveapp/sessions.go`,
  `internal/serveapp/main.go`, `docs/integrations/claude-code.md`, `docs/integrations/opencode.md`,
  `docs/tasks/task-tool-grammar-union-2026-09.md`, `docs/tasks/task-kv-architecture-2026-10.md`,
  `docs/tasks/task-embed-and-harness-ux.md`, `docs/tasks/task-halt-2026-09.md`, `docs/tasks/task-work-queue-2026-09.md`,
  `docs/completed/task-prefill-gap.md`, `docs/measurements/kv0-traffic-2026-10-13.md`,
  `docs/measurements/tool-call-failure-t0-2026-09-23.md`, `docs/measurements/tool-union-2026-09-24.md`,
  `demo/agent/README.md`, `demo/agent/agent/agent.go`.
- aikit: `README.md`, `chunk/chunk.go`, `gpu/metal_copy.go`.

**The field**

- [OpenAI unveils Codex macOS app for multi-agent coding](https://itbrief.co.nz/story/openai-unveils-codex-macos-app-for-multi-agent-coding) — IT Brief, 3 Feb 2026
- [Context Engine MCP](https://www.augmentcode.com/changelog/context-engine-mcp-in-ga) — Augment Code, 6 Feb 2026
- [What is the Agent Client Protocol?](https://www.morphllm.com/agent-client-protocol) — Morph, 3 Mar 2026
- [ACP progress report](https://zed.dev/blog/acp-progress-report) — Zed, 2 Oct 2025
- [Handling tool calls](https://platform.claude.com/docs/en/agents-and-tools/tool-use/handle-tool-calls) — the Messages API's message-structure rules, which goinfer's `/v1/messages` follows
- [Claude Code vs Codex vs Copilot CLI: local sandboxes compared](https://www.developersdigest.tech/blog/coding-agent-local-sandbox-compared-2026) — Developers Digest, 9 Oct 2026
- [Codex CLI sandbox internals: Seatbelt, Bubblewrap, Landlock](https://codex.danielvaughan.com/2026/05/03/codex-cli-sandbox-internals-seatbelt-bubblewrap-landlock-windows-dacl/) — May 2026
- [Escaping Antigravity's allow-default Seatbelt](https://www.pillar.security/blog/escaping-antigravitys-allow-default-seatbelt) — Pillar Security, 20 Jul 2026
- [DevBox](https://github.com/rudderlabs/devbox) — RudderStack, open-sourced Oct 2026; README and the author's launch post, read 2026-10-29 (§2.5)
