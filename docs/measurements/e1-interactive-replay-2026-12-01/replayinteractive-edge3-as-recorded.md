> **WITHDRAWN: NOT A READING.** `-cut-replies-as-recorded` replays each recorded `max_tokens` reply as the log's server cut it, so a
> `window_full` it produces at the end of a turn comes from that scripted stop, not from the window being modeled. Arm B rows printed
> below end the same way and are not a reading. The mode exists only to reproduce the earlier run.

## Session s_01M8QVM5RJTFMWQ6F6GJSF4F0D (3 turns, recorded window 16384)

prompt map: tokens = 178.2 + 0.2500 * bytes, fitted on 1 requests whose history matches the log; the first message is padded by 250 bytes for the instruction head

### Validity: arm A at 16384 against the log

- stop reasons: log [end_turn window_full end_turn], replay [end_turn window_full end_turn] (same: true; turns left out as within 3% of the window: [3])
- prompt fit residuals against the recorded prompts, 18 paired requests, of which only the 1 the map was fitted on are in-sample and the rest are out-of-sample: median 668 tokens, largest 3327
- tool-result byte sizes against the recorded ones: 26 paired, 5 differ, 0 recorded with no replay counterpart
  - turn 1 result 3: log 8129 bytes, replay 2792
  - turn 2 result 1: log 103 bytes, replay 2555
  - turn 2 result 3: log 103 bytes, replay 1210
  - turn 2 result 4: log 104 bytes, replay 5091
  - turn 2 result 9: log 253 bytes, replay 104

### A (bundle-v1), window 16384

- turns ended: end_turn, window_full, end_turn; each turn's last request: [2 17 18]
- requests with an estimated prompt at or above 90% of the window: 10 of 18
- tool results replaced with a "not shown" note: 16
- compactions: none

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 845 | 5 |
| 1 | 2 | 10281 | 62 |
| 2 | 3 | 10879 | 66 |
| 2 | 4 | 12269 | 74 |
| 2 | 5 | 13980 | 85 |
| 2 | 6 | 14113 | 86 |
| 2 | 7 | 14363 | 87 |
| 2 | 8 | 14659 | 89 |
| 2 | 9 | 14755 | 90 |
| 2 | 10 | 14874 | 90 |
| 2 | 11 | 14973 | 91 |
| 2 | 12 | 15094 | 92 |
| 2 | 13 | 15189 | 92 |
| 2 | 14 | 15309 | 93 |
| 2 | 15 | 15403 | 94 |
| 2 | 16 | 15497 | 94 |
| 2 | 17 | 15594 | 95 |
| 3 | 18 | 15899 | 97 |

### B (interactive-v1), window 16384

- turns ended: end_turn, window_full, end_turn; each turn's last request: [2 17 18]
- requests with an estimated prompt at or above 90% of the window: 0 of 18
- tool results replaced with a "not shown" note: 7
- compaction (summary) in turn 2, before request 6, last prompt 12508
- compaction (window) in turn 2, before request 8, last prompt 12813

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 845 | 5 |
| 1 | 2 | 6264 | 38 |
| 2 | 3 | 6862 | 41 |
| 2 | 4 | 8253 | 50 |
| 2 | 5 | 12508 | 76 |
| 2 | 6 | 9417 | 57 |
| 2 | 7 | 12813 | 78 |
| 2 | 8 | 13007 | 79 |
| 2 | 9 | 13556 | 82 |
| 2 | 10 | 13675 | 83 |
| 2 | 11 | 13773 | 84 |
| 2 | 12 | 13895 | 84 |
| 2 | 13 | 13989 | 85 |
| 2 | 14 | 14110 | 86 |
| 2 | 15 | 14203 | 86 |
| 2 | 16 | 14297 | 87 |
| 2 | 17 | 14394 | 87 |
| 3 | 18 | 14700 | 89 |

### A (bundle-v1), window 32768

- turns ended: end_turn, window_full, end_turn; each turn's last request: [2 17 18]
- requests with an estimated prompt at or above 90% of the window: 12 of 18
- tool results replaced with a "not shown" note: 10
- compactions: none

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 845 | 2 |
| 1 | 2 | 13826 | 42 |
| 2 | 3 | 14424 | 44 |
| 2 | 4 | 15814 | 48 |
| 2 | 5 | 23561 | 71 |
| 2 | 6 | 26536 | 80 |
| 2 | 7 | 30131 | 91 |
| 2 | 8 | 30427 | 92 |
| 2 | 9 | 30522 | 93 |
| 2 | 10 | 30642 | 93 |
| 2 | 11 | 30740 | 93 |
| 2 | 12 | 30862 | 94 |
| 2 | 13 | 30957 | 94 |
| 2 | 14 | 31077 | 94 |
| 2 | 15 | 31171 | 95 |
| 2 | 16 | 31265 | 95 |
| 2 | 17 | 31361 | 95 |
| 3 | 18 | 31667 | 96 |

### B (interactive-v1), window 32768

- turns ended: end_turn, window_full, end_turn; each turn's last request: [2 17 18]
- requests with an estimated prompt at or above 90% of the window: 0 of 18
- tool results replaced with a "not shown" note: 0
- compaction (window) in turn 2, before request 15, last prompt 24589

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 845 | 2 |
| 1 | 2 | 6264 | 19 |
| 2 | 3 | 6862 | 20 |
| 2 | 4 | 8253 | 25 |
| 2 | 5 | 12508 | 38 |
| 2 | 6 | 13717 | 41 |
| 2 | 7 | 17112 | 52 |
| 2 | 8 | 19626 | 59 |
| 2 | 9 | 20174 | 61 |
| 2 | 10 | 20294 | 61 |
| 2 | 11 | 21156 | 64 |
| 2 | 12 | 22309 | 68 |
| 2 | 13 | 23468 | 71 |
| 2 | 14 | 24589 | 75 |
| 2 | 15 | 24826 | 75 |
| 2 | 16 | 24920 | 76 |
| 2 | 17 | 25386 | 77 |
| 3 | 18 | 25692 | 78 |

## Session s_01M8QXJ04V86H4P63CJF7YZYPG (2 turns, recorded window 32768)

prompt map: tokens = 161.7 + 0.2673 * bytes, fitted on 5 requests whose history matches the log; the first message is padded by 0 bytes for the instruction head

### Validity: arm A at 32768 against the log

- stop reasons: log [end_turn window_full], replay [end_turn end_turn] (same: false; turns left out as within 3% of the window: [])
- prompt fit residuals against the recorded prompts, 49 paired requests, of which only the 5 the map was fitted on are in-sample and the rest are out-of-sample: median 1110 tokens, largest 3468
- tool-result byte sizes against the recorded ones: 48 paired, 7 differ, 0 recorded with no replay counterpart
  - turn 1 result 5: log 11273 bytes, replay 11189
  - turn 2 result 4: log 1826 bytes, replay 50
  - turn 2 result 5: log 103 bytes, replay 50
  - turn 2 result 8: log 103 bytes, replay 1671
  - turn 2 result 9: log 103 bytes, replay 2895
  - turn 2 result 10: log 103 bytes, replay 3395
  - turn 2 result 11: log 103 bytes, replay 1794
- **arm A does not reproduce the log's turn endings: no arm B row is read for this session.**

### A (bundle-v1), window 16384

- turns ended: end_turn, window_full; each turn's last request: [21 0]
- requests with an estimated prompt at or above 90% of the window: 5 of 21
- tool results replaced with a "not shown" note: 7
- compactions: none

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 818 | 4 |
| 1 | 2 | 2550 | 15 |
| 1 | 3 | 4346 | 26 |
| 1 | 4 | 4470 | 27 |
| 1 | 5 | 4956 | 30 |
| 1 | 6 | 8181 | 49 |
| 1 | 7 | 9388 | 57 |
| 1 | 8 | 11588 | 70 |
| 1 | 9 | 11723 | 71 |
| 1 | 10 | 13584 | 82 |
| 1 | 11 | 13686 | 83 |
| 1 | 12 | 13827 | 84 |
| 1 | 13 | 13931 | 85 |
| 1 | 14 | 14040 | 85 |
| 1 | 15 | 14219 | 86 |
| 1 | 16 | 14593 | 89 |
| 1 | 17 | 14942 | 91 |
| 1 | 18 | 15052 | 91 |
| 1 | 19 | 15181 | 92 |
| 1 | 20 | 15281 | 93 |
| 1 | 21 | 15418 | 94 |

### A (bundle-v1), window 32768

- turns ended: end_turn, end_turn; each turn's last request: [21 50]
- requests with an estimated prompt at or above 90% of the window: 19 of 50
- tool results replaced with a "not shown" note: 13
- compactions: none

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 818 | 2 |
| 1 | 2 | 2550 | 7 |
| 1 | 3 | 4346 | 13 |
| 1 | 4 | 4470 | 13 |
| 1 | 5 | 4956 | 15 |
| 1 | 6 | 8181 | 24 |
| 1 | 7 | 9388 | 28 |
| 1 | 8 | 11588 | 35 |
| 1 | 9 | 11723 | 35 |
| 1 | 10 | 13676 | 41 |
| 1 | 11 | 14620 | 44 |
| 1 | 12 | 14761 | 45 |
| 1 | 13 | 16169 | 49 |
| 1 | 14 | 16978 | 51 |
| 1 | 15 | 17157 | 52 |
| 1 | 16 | 17531 | 53 |
| 1 | 17 | 17880 | 54 |
| 1 | 18 | 18385 | 56 |
| 1 | 19 | 18802 | 57 |
| 1 | 20 | 20435 | 62 |
| 1 | 21 | 23037 | 70 |
| 2 | 22 | 24052 | 73 |
| 2 | 23 | 25009 | 76 |
| 2 | 24 | 25677 | 78 |
| 2 | 25 | 26567 | 81 |
| 2 | 26 | 26723 | 81 |
| 2 | 27 | 26831 | 81 |
| 2 | 28 | 26948 | 82 |
| 2 | 29 | 27124 | 82 |
| 2 | 30 | 27682 | 84 |
| 2 | 31 | 28620 | 87 |
| 2 | 32 | 29660 | 90 |
| 2 | 33 | 30243 | 92 |
| 2 | 34 | 30354 | 92 |
| 2 | 35 | 30462 | 92 |
| 2 | 36 | 30594 | 93 |
| 2 | 37 | 30745 | 93 |
| 2 | 38 | 30853 | 94 |
| 2 | 39 | 31028 | 94 |
| 2 | 40 | 31136 | 95 |
| 2 | 41 | 31238 | 95 |
| 2 | 42 | 31350 | 95 |
| 2 | 43 | 31544 | 96 |
| 2 | 44 | 31814 | 97 |
| 2 | 45 | 31935 | 97 |
| 2 | 46 | 32109 | 97 |
| 2 | 47 | 32247 | 98 |
| 2 | 48 | 32363 | 98 |
| 2 | 49 | 32625 | 99 |
| 2 | 50 | 32767 | 99 |
VERDICT: INCONCLUSIVE — replayinteractive: arm A did not reproduce a log's turn endings
