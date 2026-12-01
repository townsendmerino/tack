# E1 C15 tier 1: the handoff on the 35B, tasks 1, 3 and 5 (2026-11-30)

<!-- citations-at: e6b417d (the handoff-build branch) -->

**Verdict: tier 1 fails. 0 of 3 runs meet the criterion; 2 were needed.** Under the registration
(`e1-calibration-preregistration-2026-10-18.md` §21.2, committed as §20/C14 in 5f2ce61 before any run) the handoff stops
here. No screen is prepared.

## What ran

- **Arm:** B only: `fit_window`, `stop_repeats`, `result_notes`, `instructions_head`, `refuse_duplicate_edits`,
  `verify_done`, `edit_tolerances`, and `handoff`. Every run's config was checked for these eight and no other lever.
- **Build and server:** tack 5f2ce61, built clean from a pinned clone. goinfer v0.24.1 on nobara, Qwen3.6-35B-A3B
  `q4_k_m` at `-ctx 16384`, `-moe-cache-experts`, thinking off, `cuda-resident (int4)`. The 30-minute cap, snapshots
  on.
- **Time:** 2026-11-30 15:52 to 16:10 PST, under the Mac's timing lock. The cell check was clean: nobara's load 1.22 of
  16 cores, and the Mac on AC.
- **Files:** `~/tack-runs/e1/c14-tier1-2026-11-30/`, holding `launch.sh`, `launch.log` and `s1/`. The directory keeps the
  label the section had when the run began. The read is `tier1-read.txt`, from
  `go run ./tools/replayhandoff -mirrors ~/tack-runs/e1/mirrors -tier1 s1/runs/results.jsonl` (the scorer is 084c7e5,
  committed before any tier-1 result).

## The read

| task | tests | handoff fired | at prompt | findings request: prompt, reply tokens | after the handoff | fallback | named gold | edited gold | meets |
|---|---|---|---|---|---|---|---|---|---|
| 1 | fail (`window_full`) | yes, before request 28 | 15,591 | 15,772, 196 | 2,543 | **yes (anchors)** | no | no | no |
| 3 | **pass** | no | | | | | | yes | no |
| 5 | **pass** | no | | | | | | yes | no |

## What it says

- **Where it fired, the cliff left no room for findings.** In task 1, R3 fired before request 28, at a 15,591-token
  prompt. With the ask added, the findings request's estimate left about 196 tokens for the reply. That is above the
  128-token floor, so tack asked. The reply used all 196 tokens and gave no usable findings call, so the handoff fell
  back to the anchors, with no findings and no re-read code. Gate 0b's caveat predicted this: R3 fires at a median of
  88% of the window.
- **After the fallback, the run did what failing runs do.** The prompt dropped to 2,543 tokens. The model then read
  `internal/loadflags/loadflags.go` in pieces again until the window filled (`window_full` at 16,069, request 46). The
  anchors alone did not carry it to an edit.
- **Two of the three runs passed without the handoff firing.** Tasks 3 and 5 passed their tests and edited gold, but never
  reached a third unchanged repeat, so the handoff did nothing in them. Under the criterion they count as not met: a run
  where the handoff does not fire does not exercise it. Their passes are B's bundle, as in earlier screens, and say
  nothing about the handoff.

## What follows

Under §21.2, the candidate stops. **Decided (Francis, 2026-11-30 16:54): the handoff stops.** No night runs, and the
build is not merged: it stays on the `handoff-build` branch (closed draft #237). The tool that read both gates is on
main (`tools/replayhandoff`, #228). Questions this leaves open, not being pursued:

- **Fire earlier.** On these runs the cliff and the third repeat come together. A trigger that fires with room for
  findings would need its own gate. Gate 0 showed the budget form interrupts passing runs, and gate 0b's G4 and G6
  failed its (a).
- **Do without the findings request at the cliff.** A mechanical handoff, re-reading the anchors' symbols with no model
  call, fits the room. It is close to what `compact_at_cliff` already did (C10, d = +1, not shown).
- **The subagent form of proposal §2.3,** which explores in a child and gives the parent a fresh window.
