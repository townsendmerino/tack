
## Session s_01M8QVM5RJTFMWQ6F6GJSF4F0D (3 turns, recorded window 16384)

prompt map: tokens = -29.3 + 0.3298 * bytes, fitted on 3 requests whose history matches the log; the first message is padded by 250 bytes for the instruction head

### Validity: arm A at 16384 against the log

- stop reasons: log [end_turn window_full end_turn], replay [end_turn window_full window_full] (same: true; turns left out as within 3% of the window: [3])
- estimated prompt against the recorded one, 10 paired requests: median error 338 tokens, largest 762
- tool-result byte sizes against the recorded ones: 20 paired, 1 differ, 6 recorded with no replay counterpart
  - turn 1 result 3: log 8129 bytes, replay 2570

### A (bundle-v1), window 16384

- turns ended: end_turn, window_full, window_full; each turn's last request: [2 10 0]
- requests with an estimated prompt at or above 90% of the window: 6 of 10
- tool results replaced with a "not shown" note: 14
- compactions: none

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 850 | 5 |
| 1 | 2 | 13224 | 80 |
| 2 | 3 | 14014 | 85 |
| 2 | 4 | 14630 | 89 |
| 2 | 5 | 15074 | 92 |
| 2 | 6 | 15251 | 93 |
| 2 | 7 | 15630 | 95 |
| 2 | 8 | 16021 | 97 |
| 2 | 9 | 16146 | 98 |
| 2 | 10 | 16304 | 99 |

### B (interactive-v1), window 16384

- turns ended: end_turn, end_turn, end_turn; each turn's last request: [2 17 18]
- requests with an estimated prompt at or above 90% of the window: 0 of 18
- tool results replaced with a "not shown" note: 9
- compaction (summary) in turn 2, before request 6, last prompt 13919
- compaction (window) in turn 2, before request 8, last prompt 12902
- compaction (summary) in turn 2, before request 17, last prompt 14531

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 850 | 5 |
| 1 | 2 | 7999 | 48 |
| 2 | 3 | 8788 | 53 |
| 2 | 4 | 10623 | 64 |
| 2 | 5 | 13919 | 84 |
| 2 | 6 | 8423 | 51 |
| 2 | 7 | 12902 | 78 |
| 2 | 8 | 12829 | 78 |
| 2 | 9 | 13553 | 82 |
| 2 | 10 | 13711 | 83 |
| 2 | 11 | 13840 | 84 |
| 2 | 12 | 14000 | 85 |
| 2 | 13 | 14124 | 86 |
| 2 | 14 | 14283 | 87 |
| 2 | 15 | 14407 | 87 |
| 2 | 16 | 14531 | 88 |
| 2 | 17 | 4395 | 26 |
| 3 | 18 | 4798 | 29 |

### A (bundle-v1), window 32768

- turns ended: end_turn, end_turn, end_turn; each turn's last request: [2 17 18]
- requests with an estimated prompt at or above 90% of the window: 14 of 18
- tool results replaced with a "not shown" note: 13
- compactions: none

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 850 | 2 |
| 1 | 2 | 17975 | 54 |
| 2 | 3 | 18764 | 57 |
| 2 | 4 | 20598 | 62 |
| 2 | 5 | 29891 | 91 |
| 2 | 6 | 30067 | 91 |
| 2 | 7 | 30397 | 92 |
| 2 | 8 | 30787 | 93 |
| 2 | 9 | 30913 | 94 |
| 2 | 10 | 31071 | 94 |
| 2 | 11 | 31201 | 95 |
| 2 | 12 | 31361 | 95 |
| 2 | 13 | 31486 | 96 |
| 2 | 14 | 31645 | 96 |
| 2 | 15 | 31768 | 96 |
| 2 | 16 | 31893 | 97 |
| 2 | 17 | 32020 | 97 |
| 3 | 18 | 32423 | 98 |

### B (interactive-v1), window 32768

- turns ended: end_turn, end_turn, end_turn; each turn's last request: [2 17 18]
- requests with an estimated prompt at or above 90% of the window: 0 of 18
- tool results replaced with a "not shown" note: 0
- compaction (window) in turn 2, before request 9, last prompt 25627
- compaction (summary) in turn 2, before request 9, last prompt 25627
- compaction (summary) in turn 3, before request 18, last prompt 24960

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 850 | 2 |
| 1 | 2 | 7999 | 24 |
| 2 | 3 | 8788 | 26 |
| 2 | 4 | 10623 | 32 |
| 2 | 5 | 16237 | 49 |
| 2 | 6 | 17831 | 54 |
| 2 | 7 | 22310 | 68 |
| 2 | 8 | 25627 | 78 |
| 2 | 9 | 16846 | 51 |
| 2 | 10 | 17003 | 51 |
| 2 | 11 | 18141 | 55 |
| 2 | 12 | 19662 | 60 |
| 2 | 13 | 21191 | 64 |
| 2 | 14 | 22670 | 69 |
| 2 | 15 | 24221 | 73 |
| 2 | 16 | 24345 | 74 |
| 2 | 17 | 24960 | 76 |
| 3 | 18 | 11127 | 33 |

## Session s_01M8QXJ04V86H4P63CJF7YZYPG (2 turns, recorded window 32768)

prompt map: tokens = -225.6 + 0.2997 * bytes, fitted on 9 requests whose history matches the log; the first message is padded by 0 bytes for the instruction head

### Validity: arm A at 32768 against the log

- stop reasons: log [end_turn window_full], replay [end_turn window_full] (same: true; turns left out as within 3% of the window: [])
- estimated prompt against the recorded one, 47 paired requests: median error 158 tokens, largest 643
- tool-result byte sizes against the recorded ones: 46 paired, 3 differ, 2 recorded with no replay counterpart
  - turn 1 result 5: log 11273 bytes, replay 11189
  - turn 2 result 4: log 1826 bytes, replay 50
  - turn 2 result 5: log 103 bytes, replay 50

### A (bundle-v1), window 16384

- turns ended: end_turn, window_full; each turn's last request: [21 0]
- requests with an estimated prompt at or above 90% of the window: 6 of 21
- tool results replaced with a "not shown" note: 7
- compactions: none

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 510 | 3 |
| 1 | 2 | 2451 | 14 |
| 1 | 3 | 4465 | 27 |
| 1 | 4 | 4604 | 28 |
| 1 | 5 | 5149 | 31 |
| 1 | 6 | 8764 | 53 |
| 1 | 7 | 10117 | 61 |
| 1 | 8 | 12583 | 76 |
| 1 | 9 | 12733 | 77 |
| 1 | 10 | 13767 | 84 |
| 1 | 11 | 13881 | 84 |
| 1 | 12 | 14039 | 85 |
| 1 | 13 | 14155 | 86 |
| 1 | 14 | 14277 | 87 |
| 1 | 15 | 14479 | 88 |
| 1 | 16 | 14897 | 90 |
| 1 | 17 | 15288 | 93 |
| 1 | 18 | 15412 | 94 |
| 1 | 19 | 15557 | 94 |
| 1 | 20 | 15669 | 95 |
| 1 | 21 | 15822 | 96 |

### B (interactive-v1), window 16384

- turns ended: end_turn, end_turn; each turn's last request: [21 50]
- requests with an estimated prompt at or above 90% of the window: 0 of 50
- tool results replaced with a "not shown" note: 1
- compaction (summary) in turn 1, before request 15, last prompt 13082
- compaction (summary) in turn 2, before request 22, last prompt 12993
- compaction (window) in turn 2, before request 26, last prompt 12942
- compaction (summary) in turn 2, before request 26, last prompt 12942
- compaction (summary) in turn 2, before request 32, last prompt 12759
- compaction (window) in turn 2, before request 42, last prompt 13452
- compaction (summary) in turn 2, before request 42, last prompt 13452
- compaction (summary) in turn 2, before request 47, last prompt 12562
- compaction (window) in turn 2, before request 50, last prompt 12710

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 510 | 3 |
| 1 | 2 | 2451 | 14 |
| 1 | 3 | 4317 | 26 |
| 1 | 4 | 4456 | 27 |
| 1 | 5 | 5001 | 30 |
| 1 | 6 | 6486 | 39 |
| 1 | 7 | 7840 | 47 |
| 1 | 8 | 8588 | 52 |
| 1 | 9 | 8738 | 53 |
| 1 | 10 | 9822 | 59 |
| 1 | 11 | 10826 | 66 |
| 1 | 12 | 10985 | 67 |
| 1 | 13 | 12175 | 74 |
| 1 | 14 | 13082 | 79 |
| 1 | 15 | 8189 | 49 |
| 1 | 16 | 8608 | 52 |
| 1 | 17 | 8999 | 54 |
| 1 | 18 | 9565 | 58 |
| 1 | 19 | 10033 | 61 |
| 1 | 20 | 11864 | 72 |
| 1 | 21 | 12993 | 79 |
| 2 | 22 | 10123 | 61 |
| 2 | 23 | 11195 | 68 |
| 2 | 24 | 11944 | 72 |
| 2 | 25 | 12942 | 78 |
| 2 | 26 | 10633 | 64 |
| 2 | 27 | 10753 | 65 |
| 2 | 28 | 10885 | 66 |
| 2 | 29 | 11082 | 67 |
| 2 | 30 | 11707 | 71 |
| 2 | 31 | 12759 | 77 |
| 2 | 32 | 7482 | 45 |
| 2 | 33 | 8800 | 53 |
| 2 | 34 | 9747 | 59 |
| 2 | 35 | 10196 | 62 |
| 2 | 36 | 10344 | 63 |
| 2 | 37 | 10513 | 64 |
| 2 | 38 | 11072 | 67 |
| 2 | 39 | 11268 | 68 |
| 2 | 40 | 12049 | 73 |
| 2 | 41 | 13452 | 82 |
| 2 | 42 | 8876 | 54 |
| 2 | 43 | 9673 | 59 |
| 2 | 44 | 9976 | 60 |
| 2 | 45 | 11277 | 68 |
| 2 | 46 | 12562 | 76 |
| 2 | 47 | 9874 | 60 |
| 2 | 48 | 11128 | 67 |
| 2 | 49 | 12710 | 77 |
| 2 | 50 | 11492 | 70 |

### A (bundle-v1), window 32768

- turns ended: end_turn, window_full; each turn's last request: [21 47]
- requests with an estimated prompt at or above 90% of the window: 22 of 47
- tool results replaced with a "not shown" note: 15
- compactions: none

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 510 | 1 |
| 1 | 2 | 2451 | 7 |
| 1 | 3 | 4465 | 13 |
| 1 | 4 | 4604 | 14 |
| 1 | 5 | 5149 | 15 |
| 1 | 6 | 8764 | 26 |
| 1 | 7 | 10117 | 30 |
| 1 | 8 | 12583 | 38 |
| 1 | 9 | 12733 | 38 |
| 1 | 10 | 14923 | 45 |
| 1 | 11 | 15981 | 48 |
| 1 | 12 | 16139 | 49 |
| 1 | 13 | 17717 | 54 |
| 1 | 14 | 18624 | 56 |
| 1 | 15 | 18825 | 57 |
| 1 | 16 | 19244 | 58 |
| 1 | 17 | 19635 | 59 |
| 1 | 18 | 20201 | 61 |
| 1 | 19 | 20669 | 63 |
| 1 | 20 | 22500 | 68 |
| 1 | 21 | 25416 | 77 |
| 2 | 22 | 26554 | 81 |
| 2 | 23 | 27627 | 84 |
| 2 | 24 | 28376 | 86 |
| 2 | 25 | 29373 | 89 |
| 2 | 26 | 29548 | 90 |
| 2 | 27 | 29668 | 90 |
| 2 | 28 | 29800 | 90 |
| 2 | 29 | 29997 | 91 |
| 2 | 30 | 30118 | 91 |
| 2 | 31 | 30248 | 92 |
| 2 | 32 | 30369 | 92 |
| 2 | 33 | 30491 | 93 |
| 2 | 34 | 30615 | 93 |
| 2 | 35 | 30736 | 93 |
| 2 | 36 | 30884 | 94 |
| 2 | 37 | 31053 | 94 |
| 2 | 38 | 31174 | 95 |
| 2 | 39 | 31370 | 95 |
| 2 | 40 | 31491 | 96 |
| 2 | 41 | 31606 | 96 |
| 2 | 42 | 31731 | 96 |
| 2 | 43 | 31948 | 97 |
| 2 | 44 | 32251 | 98 |
| 2 | 45 | 32386 | 98 |
| 2 | 46 | 32582 | 99 |
| 2 | 47 | 32737 | 99 |

### B (interactive-v1), window 32768

- turns ended: end_turn, end_turn; each turn's last request: [21 50]
- requests with an estimated prompt at or above 90% of the window: 0 of 50
- tool results replaced with a "not shown" note: 0
- compaction (window) in turn 2, before request 33, last prompt 25511
- compaction (summary) in turn 2, before request 33, last prompt 25511
- compaction (window) in turn 2, before request 47, last prompt 24907
- compaction (summary) in turn 2, before request 47, last prompt 24907

| turn | request | estimated prompt | % of window |
|---|---|---|---|
| 1 | 1 | 510 | 1 |
| 1 | 2 | 2451 | 7 |
| 1 | 3 | 4317 | 13 |
| 1 | 4 | 4456 | 13 |
| 1 | 5 | 5001 | 15 |
| 1 | 6 | 6486 | 19 |
| 1 | 7 | 7840 | 23 |
| 1 | 8 | 8588 | 26 |
| 1 | 9 | 8738 | 26 |
| 1 | 10 | 9822 | 29 |
| 1 | 11 | 10826 | 33 |
| 1 | 12 | 10985 | 33 |
| 1 | 13 | 12175 | 37 |
| 1 | 14 | 13082 | 39 |
| 1 | 15 | 13283 | 40 |
| 1 | 16 | 13702 | 41 |
| 1 | 17 | 14093 | 43 |
| 1 | 18 | 14659 | 44 |
| 1 | 19 | 15127 | 46 |
| 1 | 20 | 16958 | 51 |
| 1 | 21 | 18087 | 55 |
| 2 | 22 | 19225 | 58 |
| 2 | 23 | 20298 | 61 |
| 2 | 24 | 21047 | 64 |
| 2 | 25 | 22044 | 67 |
| 2 | 26 | 22219 | 67 |
| 2 | 27 | 22339 | 68 |
| 2 | 28 | 22471 | 68 |
| 2 | 29 | 22668 | 69 |
| 2 | 30 | 23293 | 71 |
| 2 | 31 | 24346 | 74 |
| 2 | 32 | 25511 | 77 |
| 2 | 33 | 15291 | 46 |
| 2 | 34 | 16238 | 49 |
| 2 | 35 | 16687 | 50 |
| 2 | 36 | 16835 | 51 |
| 2 | 37 | 17004 | 51 |
| 2 | 38 | 17563 | 53 |
| 2 | 39 | 17759 | 54 |
| 2 | 40 | 18539 | 56 |
| 2 | 41 | 19943 | 60 |
| 2 | 42 | 21220 | 64 |
| 2 | 43 | 22018 | 67 |
| 2 | 44 | 22321 | 68 |
| 2 | 45 | 23622 | 72 |
| 2 | 46 | 24907 | 76 |
| 2 | 47 | 16525 | 50 |
| 2 | 48 | 17778 | 54 |
| 2 | 49 | 19360 | 59 |
| 2 | 50 | 20809 | 63 |
VERDICT: PASS — replayinteractive: replays done; arm A reproduces each log's turn endings
