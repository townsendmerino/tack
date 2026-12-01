# The fits-the-window ceiling on the 12 calibration tasks, with no model, 2026-11-30

<!-- citations-at: 76f39bf -->

Design-review proposal §3 item 1 (`docs/design/proposal-design-review-2026-11-09.md`): a task whose least possible
context does not fit in half a 16k window cannot pass under any loop. This record is ordinary engineering: it applies no
registered rule, settles no direction by itself and changes no task set or setting. It feeds code mode's screen (HA-3)
and, if Francis picks it, the re-mined set (§3 item 2).

**Reading: all 12 calibration tasks fit.**
- With the real Qwen2.5 tokenizer, the largest minimum is 5,068 tokens (task 5, statement included), against a ceiling
  of 8,192. That leaves at least 3,100 tokens of room on every task.
- The four tasks that pass 0 of 3 in every arm (2, 6, 7 and 9) need 4,971, 2,195, 2,112 and 4,874 tokens. Their
  failures are not explained by the window's floor.
- The ceiling removes none of the 12.

## What was counted

`tools/fitceiling` counts four things for each task in `eval/e1/calibration.jsonl`:
- **Gold:** `pilot.FixGold`'s widened spans, the fix's non-test hunks at base widened to their enclosing symbols, as text.
- **Tests:** the named tests' source at the fix commit, doc comments included.
- **Output:** the named tests' output at base, with the commit's test files in place. It runs in the miner's environment
  as `GOWORK=off GOFLAGS=-mod=mod CGO_ENABLED=0 go test -count=1 -timeout 120s -buildvcs=false -run '^(…)$' <packages>`,
  without `-json`, with the module cache's download lines dropped. It is cut to `tack fix`'s 6 KiB cap, which none
  reached. A run whose named tests pass at base, that was stopped, or that go test timed out is refused and named in the
  tool's verdict; none of the 12 was.
- **Fixed prompt:** the 1,316 tokens `TestFixedPromptBudget` recorded with goinfer's `count_tokens` and the Qwen2.5
  tokenizer, for the edit system prompt and the widest tool set.

The minimum is their sum. "+ statement" adds the task statement.

## Readings

Tokens are counted two ways.
- **The tool's report** (`fit-ceiling-calibration-2026-11-30/report.md`) uses bytes/3.6, an estimate, for every count but
  the fixed prompt.
- **The "Qwen2.5" columns** count the same texts (`-dump`) with goinfer's GGUF tokenizer, from
  `qwen2.5-coder-0.5b-instruct-q4_k_m.gguf`.
  - The counting program runs outside tack's tree, since tack does not link goinfer. It is kept beside this record as
    `tokcount.go.txt`, with its `go.mod` as `tokcount.go.mod.txt`.
  - Its output, one line per text with bytes, tokens and their ratio, is `qwen-tokens.tsv`.

Over all the texts the real rate is 3.29 bytes a token, so bytes/3.6 undercounts by about 9%. The undercount varies
widely by task, from within 2% (tasks 5, 6 and 11) to 19–23% (tasks 4, 12 and 9) of the part that is not the fixed prompt.
So bytes/3.6 should not be read per task; the verdict above rests on the Qwen2.5 counts.

| task | repo | gold lines | minimum, bytes/3.6 | minimum, Qwen2.5 | + statement, Qwen2.5 | fits |
|---:|---|---:|---:|---:|---:|:---:|
| 1 | goinfer | 30 | 3,217 | 3,394 | 3,505 | yes |
| 2 | goinfer | 155 | 4,585 | 4,823 | 4,971 | yes |
| 3 | goinfer | 161 | 3,916 | 4,013 | 4,218 | yes |
| 4 | goinfer | 42 | 2,044 | 2,218 | 2,377 | yes |
| 5 | goinfer | 225 | 4,902 | 4,894 | 5,068 | yes |
| 6 | goinfer | 25 | 2,017 | 2,034 | 2,195 | yes |
| 7 | ken | 2 | 1,894 | 1,966 | 2,112 | yes |
| 8 | goinfer | 36 | 2,076 | 2,170 | 2,319 | yes |
| 9 | goinfer | 44 | 3,862 | 4,642 | 4,874 | yes |
| 10 | ken | 134 | 3,138 | 3,288 | 3,414 | yes |
| 11 | ken | 9 | 1,801 | 1,803 | 1,911 | yes |
| 12 | aikit | 26 | 1,853 | 1,991 | 2,130 | yes |

## Limits of the reading

- **The tokenizer is Qwen2.5's, not the 35B's.** Qwen3's tokenizer uses the same byte-level BPE vocabulary with more
  special tokens; that is assumed here, not checked against the 35B's own GGUF.
- **Gold is the base's code around the fix, so it can undercount.**
  - Code the fix adds is not in it.
  - Task 7's gold is two lines, `const (`, because `FixGold` could not widen a hunk inside a const block to a symbol.
  - Task 7's minimum would stay far under the ceiling even several times larger.
- **Two outputs are build failures, not assertion failures.** Tasks 3 and 5 fail to build at base, because the
  commit's tests name symbols the fix adds (`undefined: transcodeSelfCheck`). That is what a person, or `tack fix`,
  would see.
- **The minimum is a floor, not an estimate of a run.** It leaves out the model's replies and edits, every read that
  does not land on gold, and every call's framing. Fitting it is necessary to pass, not enough to pass.

## How it was run

On mbp2 (Linux), 2026-11-30, about 100 seconds:
- The mirrors were made with `git clone --mirror` from the local goinfer, ken and aikit checkouts, which hold every base
  and fix commit.
- The tool ran as `go run ./tools/fitceiling -mirrors ~/tack-runs/fitceiling-2026-11-30/mirrors -dump
  ~/tack-runs/fitceiling-2026-11-30/dump`, ending `VERDICT: PASS — fitceiling: 12 tasks measured`.
- An earlier run that kept `go: downloading` lines in the output is superseded; it gave the same 12 of 12.
- After the follow-up that refuses a passing, stopped or timed-out base run, the tool ran again over the same mirrors. It
  still ended `VERDICT: PASS — fitceiling: 12 tasks measured`, with the same table. Its texts differ from the first
  run's only in the test timings on `FAIL` lines. That run's report is `report.md` here; its dumps and log are in
  `~/tack-runs/fitceiling-2026-11-30/rerun/` on mbp2.
