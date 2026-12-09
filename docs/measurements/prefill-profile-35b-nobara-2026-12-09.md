# Where the 35B's session time goes on nobara, and its prefill against llama.cpp (2026-12-09)

<!-- citations-at: tack d43572d, goinfer e635cb487, llama.cpp a37cc46 -->

**Status: read 2026-12-09. A diagnostic, not registered: it moves no tack default. It was taken to tell the owner
whether the 35B's slowness can be fixed and where, after the model screen kept the model
(`docs/measurements/model-screen-2026-12-08.md`).**

**Answer.** Prefill is 73% of the model time in the 35B's sessions, and about half of all model time is compaction:
the summary request and the first request after it, which prefills nearly the whole prompt again. On a real session
prompt, llama.cpp runs the same GGUF on the same card 3.5 times as fast as goinfer for a cold 16,375-token prefill and
5.0 to 5.8 times as fast for appends at 16,000 to 24,500 tokens of depth; it decodes 1.9 times as fast at depth. That
is llama.cpp at its default batch of 512 tokens, where its own prefill is 85% expert uploads; at a batch of 4,096 the
same cold prefill takes it 12.4 s, 12.7 times as fast as goinfer. So neither the hardware nor the uploads are the
limit. goinfer's own profiler puts a cold 16,384-token prefill at 39% attention, 36% expert-layer
work that is not uploads, 17% expert uploads and 7% dense projections. No setting fixes it: fewer cache slots with
wider passes buy 9% to 16% on prefill and cost about 11% on decode. The owner's decisions are under "What follows".

## What ran

- **Box:** nobara, a Ryzen 9 5900XT with an RTX 2070 SUPER (8 GB, driver 620.70.06), 2026-12-09 07:29 to 09:18 PST,
  each phase under the exclusive timing lock with nothing else on the box. Load average at each cell's start was under
  3.
- **Model:** Qwen3.6-35B-A3B q4_k_m from `~/models` (and goinfer's int4 CUDA sidecar of it). Window 32,768 unless said.
- **goinfer-serve:** `4e4ef31cd`, the model screen's build (sha256 `fffe16e8…23d04cb`, in that record), started as tack
  starts it: `-ctx 32768 -backend cuda -moe-cache-experts`. Its plan: 56 expert-cache slots a layer, passes of 1,024
  rows, f32 KV.
- **goinfer's profiler:** `backend/cuda/prefill_decomp_test.go:TestPrefillDecomp` at goinfer `e635cb487`, a test binary
  built from a `git archive` of that commit (sha256 `8e85efae6436848a774d74bcebdf36a41b232b11ccde50923ed51d019c40d032`).
  Its rows are random token ids.
- **Peers:** llama.cpp `a37cc46` (`llama-server -c 32768 -np 1`, which by default fits what it can on the card: 6.6 GB
  of VRAM) and Ollama 0.32.5, on the same GGUF. The head-to-head ran llama.cpp at its default batch of 512 tokens;
  "How llama.cpp runs the same prefill" varies that.
- **The prompt:** the content of the model screen's ken-search-path conversation on the 35B (the one whose third turn
  ran past the cap), rendered as plain text from the session's events: 26,623 tokens (sha256 of the text
  `b64f73b0…16519629`), with two prefixes cut at token boundaries, 16,375 tokens (`32c4aabc…f548eae`) and 24,553
  (`c948a0b7…7c044d7`). Each request sends one of them as a raw completion prompt at temperature 0. The prompt is a
  real session's content and is kept out of the repository.
- **Files:** `~/tack-runs/prefill-profile-2026-12-09/` on nobara (scripts `phase0.sh` to `phase4.sh`, a `.log` each,
  server logs per cell), with the logs copied to the same folder on the Mac under `nobara/`.

## Where a session's time goes

From the usage events of the two complete 35B conversations in the model screen (108 requests, 3,557 s of model time,
203,817 tokens prefilled, 23,690 decoded), a least-squares fit of each request's time on its tokens and their depth:

| part | cost | share of model time |
|---|---|---|
| prefill | 8.02 ms/token, plus 0.394 ms/token for each 1,000 tokens of depth | 73% |
| decode | 24.4 ms/token, plus 0.63 ms/token for each 1,000 tokens of depth | 25% |
| fixed, per request | 0.71 s | 2% |

The fit's R² is 0.9998 and its median error 0.32 s a request. It gives prefill 119 tok/s at 1,000 tokens of depth, 70
at 16,000 and 57 at 24,000; decode 40, 29 and 25 tok/s.

**Compaction is where the prefill goes.** Eight requests prefilled nearly their whole prompt and carried 110,114 of the
203,817 prefilled tokens (54%):

- six are the first request after a compaction. The compacted prompt is the fixed prefix, the summary and the recent
  tail, so only its first 640 tokens match the server's cache. They prefilled 13,890 to 19,230 tokens in 162 to 230 s
  each. Four reused the 640 tokens; the first one in each conversation reused nothing;
- two are summary requests made outside the conversation (6,284 and 5,894 tokens, nothing reused, 113 and 99 s).

Those eight took 1,383 s, 39% of the model time. The six summary requests made in context (about 25,000 tokens of
prompt, nearly all reused, 1,200 to 1,900 tokens out) took another 452 s. Together compaction is 52% of the two
conversations' model time: eight compactions, by the driver's count, in 69 minutes of wall time.

Outside compaction the cache mostly held. Of 92 requests that followed another request of the same conversation, 72
reused everything before them; the other 20 prefilled the previous reply again (2,023 tokens in all, 1% of the
prefill).

## goinfer against llama.cpp on the real prompt

A fresh server for each cell, in the order goinfer, llama.cpp, llama.cpp, goinfer. Both cells of each engine are shown;
they agree within 1%.

| request | goinfer `4e4ef31cd` | llama.cpp `a37cc46` | llama.cpp is |
|---|---|---|---|
| cold, 16,375 tokens | 158.0, 159.0 s (103 tok/s) | 45.4, 45.3 s (361 tok/s) | 3.5× as fast |
| 8,177 more at 16,376 of depth | 118.0, 118.2 s (69 tok/s) | 23.4, 23.4 s (350 tok/s) | 5.0× |
| 2,069 more at 24,554 of depth | 35.0, 35.1 s (59 tok/s) | 6.0, 6.0 s (345 tok/s) | 5.8× |
| decode at 26,600 of depth | 23.4, 23.3 tok/s | 44.8, 45.9 tok/s | 1.9× |

- **The peer is llama.cpp at its default.** On a cold 4,080-token probe it prefilled at 371 tok/s; with every
  expert's weights kept in host memory (`-ngl 99 --cpu-moe`, 3.0 GB of VRAM) 308; Ollama 317. Ollama decoded at 22.8
  tok/s against llama.cpp's 48.6.
- **llama.cpp barely slows with depth** (361 to 345 tok/s); goinfer loses 43% (103 to 59).
- goinfer's decode figure is the 63 tokens after the first; llama.cpp's is its own reported rate over 64.

## goinfer's own split

`TestPrefillDecomp`, one profiled run a cell, 1,024-row passes and 56 cache slots as it planned them. Seconds:

| cell | wall | dense projections | attention | recurrence | glue | expert layers | expert misses | uploaded |
|---|---|---|---|---|---|---|---|---|
| cold 2,048 | 12.46 | 1.35 | 0.90 | 0.14 | 0.02 | 10.03 | 15,044 | 25 GiB |
| cold 8,192 | 62.71 | 5.44 | 16.44 | 0.57 | 0.08 | 40.21 | 59,552 | 98 GiB |
| 2,048 at 6,144 of depth | 19.49 | 1.36 | 7.95 | 0.14 | 0.02 | 10.06 | 14,805 | 24 GiB |
| cold 16,384 | 152.70 | 10.87 | 60.13 | 1.14 | 0.15 | 80.49 | 118,826 | 196 GiB |
| 2,048 at 14,336 of depth | 24.37 | 1.37 | 12.72 | 0.14 | 0.02 | 10.11 | 14,865 | 25 GiB |

- The synthetic cold 16,384 (152.7 s) is within 4% of the real prompt's cold 16,375 (158 to 159 s), so the split
  carries over to real text.
- **Attention is the whole depth cost:** 0.44 ms/token in the cold 2,048 cell, 6.2 ms/token at 14,336 of depth, which is
  the fit's 0.39 ms/token per 1,000 tokens. It is 39% of a cold 16,384 and 52% of the deep append. Every cell ran the
  exact kernels: the profiler counts no fused-attention and no tensor-core launch, because goinfer keeps both off for
  models with recurrent layers and its fused attention does not serve this model's head size (256).
- **The expert layers cost the same for every token,** 4.9 ms. No expert was found in the cache during any prefill
  (0 hits), and every upload was synchronous.
- Recurrence and glue are 1%.

**What an expert upload costs.** The same test at a cold 4,096 tokens (window 8,192, 64 slots) with the pass width
forced:

| rows a pass | wall | tok/s | expert layers | expert misses | uploaded |
|---|---|---|---|---|---|
| 256 | 39.96 s | 102.5 | 33.44 s | 93,204 | 154 GiB |
| 512 | 31.63 s | 129.5 | 25.04 s | 53,954 | 89 GiB |
| 1,024 | 26.73 s | 153.3 | 20.18 s | 30,109 | 50 GiB |
| 2,048 | 23.86 s | 171.7 | 17.15 s | 16,328 | 27 GiB |
| 4,096 | out of device memory | | | | |

The expert-layer time fits 13.7 s plus 0.212 ms for each miss at all four widths, and the other parts do not move. So
each distinct expert a pass admits costs about 0.21 ms (1.69 MiB of weights; were it all transfer, 8 GiB/s, so mostly
the bus), and 3.34 ms/token of the expert layers is not uploads. For the cold 16,384 cell that splits the 80.5 s into
about 25 s of uploads (17% of the prefill) and 55 s of other work (36%). The profiler does not split the 55 s further;
about 320 kernel launches a token remain outside the per-expert ones.

**Settings on the real prompt.** goinfer-serve `4e4ef31cd` with `-moe-cache-slots` and `GOINFER_PREFILL_CHUNK`, one
cell each (the default row is the two cells above):

| rows a pass / cache slots | cold 16,375 | expert misses | 8,177 more | 2,069 more | decode |
|---|---|---|---|---|---|
| 512 / 56 | 183.3 s | 276,733 | 131.6 s | 38.4 s | 24.0 tok/s |
| 1,024 / 56, the default | 158.0, 159.0 s | 149,013 | 118.0, 118.2 s | 35.0, 35.1 s | 23.4, 23.3 tok/s |
| 2,048 / 32 | 143.8 s | 77,898 | 111.7 s | 33.5 s | 20.9 tok/s |
| 4,096 / 32 | 133.8 s | 40,052 | 107.5 s | 32.9 s | 20.8 tok/s |

The cold prefill moves by the same 0.21 ms a miss on real text. With no uploads at all it would still take about 125 s
against llama.cpp's 45 s. tack's config for this model stays as it is.

## How llama.cpp runs the same prefill

Read in its source at `a37cc46` after the head-to-head, then checked with five more cells (`phase4.sh`, 10:28 to
10:30 PST, under the exclusive lock, load average 1.1 to 1.2 at each cell's start).

- **It uploads experts too.** For a batch of 32 tokens or more it runs every expert layer on the card, and for a layer
  whose experts are in host memory it uploads the experts that batch uses
  (`ggml/src/ggml-backend.cpp:ggml_backend_sched_backend_id_from_cur`, its `1.off` case;
  `ggml/src/ggml-cuda/ggml-cuda.cu:ggml_backend_cuda_device_offload_op`;
  `src/llama-context.cpp:sched_copy_experts`). Its default fit holds every dense tensor and about 7 of the 40 layers'
  experts on the card. `--cpu-moe` says where the weights are kept: at prefill they are uploaded, and only at decode
  do they run on the CPU.
- **One launch per weight matrix covers every expert.** `ggml/src/ggml-cuda/mmid.cu:mm_ids_helper` builds the grouping
  of rows by expert on the card, and `ggml/src/ggml-cuda/mmq.cuh:launch_mul_mat_q` takes the expert as a grid
  dimension. goinfer launches per expert and per row: 1,404,210 launches of all kinds for the cold 4,096 tokens at
  1,024 rows (the width sweep's log), about 8,800 a layer in each pass.
- **Its attention kernel** for head dim 256 on this card generation takes 4 query rows by the 8 query heads of a KV
  head in one block, on tensor cores over f16 keys and values
  (`ggml/src/ggml-cuda/fattn.cu:ggml_cuda_flash_attn_ext_mma_f16_switch_ncols2`).

| cell (cold, 1 token out) | tokens | prefill | tok/s |
|---|---|---|---|
| default, batch 512 (the control) | 16,374 | 45.5 s | 360 |
| batch 2,048 (`-b 2048 -ub 2048`) | 16,374 | 17.3 s | 948 |
| batch 4,096 (`-b 4096 -ub 4096`) | 16,374 | 12.4 s | 1,315 |
| every expert in host memory, batch 2,048 (`-ngl 99 --cpu-moe -b 2048 -ub 2048`) | 4,080 | 4.72 s | 864 |
| uploads off, batch 512 (`--no-op-offload`) | 4,080 | 11.5 s | 355 |

- **Its default is bound by the uploads.** goinfer's counters on the same prompt give the experts a layer admits in a
  pass: 216 of 256 at 512 rows, 243 at 2,048, 250 at 4,096. At 522 MB of expert tensors a layer and 33 layers in host
  memory that is 28, 8.0 and 4.1 MB a token. The three widths fit 0.42 ms a token plus those bytes at 12 GB/s: the
  2,048 cell lands within 3%, and the three 4,080-token cells that upload (the two probes above and this table's
  `--cpu-moe` cell) within about 6%.
  So at its default batch 85% of llama.cpp's prefill is uploads, and everything else costs it 0.42 ms a token, 6.9 s
  for this prompt.
- **goinfer moves fewer bytes and loses on the rest.** At 1,024 rows goinfer uploads 16 MB a token, about 32 s of
  this prompt. The other 127 s, 7.7 ms a token, is work llama.cpp does in 0.42 ms: 18 times.
- **Running the experts on the CPU is not the faster design.** With uploads off llama.cpp computes the host layers'
  experts on the CPU and reaches 355 tok/s, level with uploading at a batch of 512 and far behind the wider batches.
  The load average shows which path ran: it rose from 1.1 to 4.4 during that 12 s request and stayed at 1.2 through
  the default cell.
- **Depth:** llama.cpp's cost a token rises by 0.007 to 0.010 ms for each 1,000 tokens of depth (the batch-by-batch
  times of the 512 and 2,048 cells); goinfer's by 0.394 ms in the fit above.

## Reuse on this model

Two cases outside what tack's sessions do today, measured because they cost minutes when they happen:

- **The same prompt sent again reuses nothing.** After one generated token, the 26,623-token prompt again: goinfer
  logs `reused=0 slot=26624 div=26623` and takes 310.7 and 311.6 s to the first token. llama.cpp evaluates 4 tokens.
- **A divergence two tokens before the cached end reuses nothing.** One line appended after the prompt's final newline
  changes the last two cached tokens (`div=26622`), and all 26,636 tokens are prefilled again: 274 to 356 s over the
  three settings cells that sent it.
- Appends that extend the cached tokens exactly reuse all of them (the second and third rows of the head-to-head).

## What follows

- **The fix is goinfer's** (owner, 2026-12-09). tack does not serve this model through llama.cpp or Ollama; they are
  peers to measure against. goinfer has a prefill campaign whose causes match these readings, and a goinfer session on
  nobara was started the same day with this profile as its brief: verify and land the batched expert-layer work first,
  then the largest remaining part by measurement (attention at depth, then uploads). The reading of llama.cpp's
  source went to that session as reference the same day.
- **Nothing changes in tack's config.** No goinfer setting is worth its cost.
- **Re-measure with the same four requests** (`phase1.sh`) when goinfer lands a lever.
- **Compaction is tack's own half of this.** Faster prefill shrinks the 39%; the summary requests' 13% is decode. How
  often tack compacts at a 32,768 window, and how long a summary it asks for, were not varied here.

## Limits

- One model, one card, one prompt. The settings cells are one cell each.
- The profiler's rows are random token ids. Its total matches real text within 4%, and real text used more distinct
  experts a pass (149,013 misses against 118,826 at 16k).
- The fit is over two conversations from one afternoon, on goinfer `4e4ef31cd`. goinfer pull request 1674 (side requests
  no longer evict a conversation's cache) merged after that build.
- The head-to-head ran llama.cpp at its defaults. The batch-width cells are one run each, and its answers were not
  checked at any width: this compares speed on the same weights, not quality.
- llama.cpp's upload bytes are computed from goinfer's count of the experts a pass admits on the same prompt, not
  read from llama.cpp, and the 12 GB/s and 0.42 ms a token are a two-term fit to three cells.
- The projected gain in goinfer is not measured. What is measured is that the same card runs this prefill 3.5 to 5.8
  times as fast under another engine at its defaults, and 12.7 times at a batch of 4,096.
