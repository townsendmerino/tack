# Task: build the design-review decisions (2026-11)

> **Status 2026-11-30: open.** Decided by Francis, 2026-11-30, on the leans in
> `docs/design/proposal-design-review-2026-11-09.md` §8:
>
> | # | decision | now |
> |---|---|---|
> | 1 | explore-then-edit handoff (§2) | **yes, now.** The P1 screen it was to wait for ran on 2026-11-29 (night); its results file is `~/tack-runs/e1/p1-screen-2026-11-25/runs/results.jsonl` on the Mac |
> | 6 | ADR-008 (center on the 35B, state the Mac tiers) | yes, written **after** the handoff's screen reads, on purpose: the P1 screen already gave the opencode comparison; not in this task. ADR-008 is now the repository-visibility record, so this one takes the next free number |
> | 9 | freeze the always-ask guard (§5.4) | yes, now (Track D, item 2) |
> | 10 | named profiles (§5.6) | yes, now |
> | 11 | `tack fix <test>` | yes, **pulled ahead of P1's exit**; the run autopsy stays after P1's exit |
>
> Plus two smaller code items: a verification command that is not Go-only, and a startup check (`tack doctor`).
>
> Three tracks, each a list in order, one pull request per item. Facts read at tack main `24b2074`.

---

## Rules for every track

- `CLAUDE.md` governs; this doc adds no rule that contradicts it.
- **Worktrees:** `git worktree add -b <branch> <path outside any .claude directory> origin/main`. `go.work` is gitignored:
  use one locally only, never commit it.
- **Pull requests:** one per item, red-first tests, at most two open per author. A pull request is not merged by its
  author: the coordinator reads the diff, gets a second review and merges. Merge main into the branch when main moves;
  never rebase, never force-push, never `--no-verify`.
- **Machine time:** CLAUDE.md's run-budget rules hold. Builds and tests go through the Mac's timing lock, and not while a
  night job is running on the Mac. On nobara, check the timing lock and the night queue before any model run. **Anything
  over about two hours of card time, any registration choice and any change of direction goes to the owner first**, and
  is never started on the author's own say.
- **Rigor matched to stakes:** full measurement discipline (registered before running, gates) only for the handoff's
  screen, whose number settles a direction. Everything else is ordinary engineering with tests.
- When a track's list is done, say what would come next.

---

## Track H: the explore-then-edit handoff

Spec: proposal §2.1 to §2.4. In order:

1. **Gate 0 (no model, minutes).** A replay tool on the pattern of `tools/replaycontext`, over the existing 35B runs at
   16k (the C8 to C10 records' runs). Read both shares in §2.4 (passing runs whose first edit came before 50% of the
   window, pass ≥ 80%; failing runs that had read the gold symbol by then, pass ≥ 70%). One move of the budget (40% or
   60%) is allowed on a miss; a second miss stops the track: write it up and report. Record under `docs/measurements/`.
2. **Build `[run] handoff`**, off by default: the `findings` tool (its schema must fit the fixed-prompt budget;
   `TestFixedPromptBudget`), the trigger at the explore budget, a `handoff` compaction recorded so `loop.Rebuild` replays
   it, the re-read of named symbols through ken within 30% of the window, the mechanical-anchor fallback, at most once per
   turn. System prompt and tool list stay byte-identical across the handoff. Tier-0 and cassette tests.
3. **Registration:** the screen in §2.4, written as the pre-registration file's next amendment, committed before any
   tier-1 run. It says what proposal §3 means for the read (the old 12-task set has little room; five screens in a row
   parked or not shown). A is the bundle, named by its explicit list of settings, fixed at registration; B is A plus `handoff`. If the `bundle-v1`
   profile lands before the night run, the launcher checks that A's resolved `[run]` is identical to that list.
4. **Tier 1 (about 30 minutes, by day, on nobara when it is free):** tasks 1, 3 and 5, one run each. Pass: in at least 2
   of 3 the findings name the gold symbol and the edit phase edits inside it. A fail stops the track: write it up and
   report.
5. **The screen (about 4 hours, a night):** prepare the launcher and the fit check, then ask the owner. The owner
   approves the night; nothing is queued before that.

## Track P: product items

In this order, one pull request each:

1. **Named profiles (proposal §5.6).** A `profile` setting in `[run]`; `bundle-v1` names the adopted bundle's seven
   settings exactly as C6-powered adopted them (`fit_window`, `stop_repeats`, `result_notes`, `instructions_head`,
   `refuse_duplicate_edits`, `verify_done`, `edit_tolerances`; check this list against pre-registration §12.25 and the
   c6-powered record, which govern). An explicit setting overrides its profile's value. **A config with no profile gets
   `bundle-v1`**, so what ships is the measured loop. `snapshots` stays its own setting (on). **Keep every measured run
   reproducible:** the eval and pilot runners pin a profile (`none` for an arm that had no bundle) so a re-run of any
   registered arm builds the same request it did; add a test that each registered arm's resolved `[run]` is unchanged by
   this change, over every path that resolves `[run]`: the eval and pilot runners, the replay tools (`tools/replay*`),
   cassettes and any arm config file, not only the runners. No switch is removed (`mask_observations`, `compact_at_cliff`, `best_of` stay). Update DESIGN §6.3's
   budgets paragraph and the README's "What works today" if it names settings.
2. **A verification command that is not Go-only.** Today `verify_done` and the `done` report count only `go build`,
   `go vet` and `go test`. Add: a workspace's own verification commands, declared in tack's config (a `[verify]` table, or
   wherever tack's config already keeps per-workspace settings), always count; and a short built-in list beside Go's
   (`pytest`, `npm test` and `pnpm test`, `cargo build` and `cargo test`, `make test`), parsed through
   `perms.Engine.Analyze` as Go's are. Go's behavior and the refusal text stay byte-identical, so registered screens are
   unchanged (test it). Counting a command as a verification never changes a permission or sandbox decision, and only
   tack's own config (the user's) may declare verification commands: a file inside the workspace may not.
3. **Startup check: `tack doctor`, then a session-start probe.** `tack doctor` reports, one line each with a pass or
   fail: the daemon, each configured server reachable and its model's fit, ken's index for the workspace, the sandbox
   starting, and the workspace's verification command (item 2) building inside the sandbox within a short time cap. Then
   a `preflight` setting, off by default and not an eval arm setting: at session start, run the build check once in the
   sandbox; when it fails for an environment reason (sandbox denial, missing toolchain), tell the user and record it in
   the log as an environment failure, so it is never charged to the model. The model's request bytes are identical with `preflight` on or off; if they cannot
   be, it is an arm setting and says so. (October's run lost its tests to the sandbox
   refusing loopback. ADR-005 chose a fix, but it is held and not on main: Seatbelt cannot restrict listening to
   127.0.0.1 (`e1-calibration-c6-43-held-2026-10-21.md`). So a test that starts a local server still fails in the
   sandbox, and `preflight` must report that as an environment failure.)
4. **`tack fix <test>` (proposal §6 feature 2; DESIGN §17.1 candidate 1).** Runs the named test in the sandbox first; if
   it already passes, says so and stops. Otherwise the first message carries the task, the failing output (assertion,
   trace; trimmed to a share of the window) and ken's top hits for the failure. The named test is the `done` check:
   `done` is refused until that test has run since the last change, and the result says whether it passed. Works with
   `best_of` (keep the first attempt whose named test passes) and, once Track H merges, with `handoff`. Not an eval arm
   setting.

Tracks H and P both touch `internal/loop` and `internal/config`: merge main often, and keep each pull request small.

## Track D: docs

1. **This task doc,** and the proposal's §8 marked: decisions 1, 6, 9, 10 and 11 decided (Francis, 2026-11-30) with
   these leans, and the "Since" line extended.
2. **Freeze the guard:** a CLAUDE.md rule and a line in DESIGN §6.6: no further review rounds on
   `internal/perms/destroy.go` that only polish. A reported bypass is still fixed, whether or not a real run met it.
3. **DESIGN §16.1 refresh** from the tree at main (dated): what is built, what is behind a setting, what is not built.
   It notes that the P1 screen ran on 2026-11-29 and cites its results file, and does not state its verdict (the record
   is not written and the read is the owner's). §0, §2.3 and §8.4 are left for ADR-008's successor.
4. **`docs/Anatomy of a tack Run.md`,** committed with a banner ("As of 2026-10-20: Qwen3-8B at 16k, before the bundle
   was adopted; every number is that morning's"), its last table (the C6 changes) marked historical, and one line under
   it for what has happened to each change since. The primer is not rewritten.
5. **`docs/design/proposal-cross-layer-trace-2026-11-13.md`,** if it was never committed, committed as is, as a proposal,
   in its own pull request.
6. **aikit: a short `AGENTS.md`** at the repository root: a map, not rules (what aikit is, its layout, how to build and
   test, pointers into CONTRIBUTING.md and docs/), under about 1,500 tokens (bytes ÷ 3.6). One pull request in aikit,
   following aikit's own rules. ken and goinfer already carry an instruction file that fits and are left alone.

---

## What goes to the owner

- The handoff's night screen (about 4 hours of card time).
- A gate 0 or tier 1 stop, with the record.
- Anything that is direction, money, security or publishing.
