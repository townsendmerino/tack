fits-the-window ceiling: half of a 16384-token window is 8192 tokens. Tokens are bytes/3.6, an estimate, except the fixed prompt's 1316, recorded with the Qwen2.5 tokenizer (internal/loop/testdata/fixed-prompt.json).

| task | repo | gold lines | gold | tests | output (raw) | output (cut) | fixed | minimum | fits | + statement | fits |
|---:|---|---:|---:|---:|---:|---:|---:|---:|:---:|---:|:---:|
| 1 | goinfer | 30 | 706 | 1088 | 107 (exit 1) | 107 | 1316 | 3217 | yes | 3338 | yes |
| 2 | goinfer | 155 | 2295 | 735 | 239 (exit 1) | 239 | 1316 | 4585 | yes | 4743 | yes |
| 3 | goinfer | 161 | 1983 | 525 | 92 (exit 1) | 92 | 1316 | 3916 | yes | 4146 | yes |
| 4 | goinfer | 42 | 362 | 307 | 59 (exit 1) | 59 | 1316 | 2044 | yes | 2204 | yes |
| 5 | goinfer | 225 | 3297 | 206 | 83 (exit 1) | 83 | 1316 | 4902 | yes | 5063 | yes |
| 6 | goinfer | 25 | 250 | 287 | 164 (exit 1) | 164 | 1316 | 2017 | yes | 2191 | yes |
| 7 | ken | 2 | 8 | 505 | 65 (exit 1) | 65 | 1316 | 1894 | yes | 2045 | yes |
| 8 | goinfer | 36 | 301 | 287 | 172 (exit 1) | 172 | 1316 | 2076 | yes | 2237 | yes |
| 9 | goinfer | 44 | 503 | 1688 | 355 (exit 1) | 355 | 1316 | 3862 | yes | 4059 | yes |
| 10 | ken | 134 | 1172 | 591 | 59 (exit 1) | 59 | 1316 | 3138 | yes | 3280 | yes |
| 11 | ken | 9 | 92 | 310 | 83 (exit 1) | 83 | 1316 | 1801 | yes | 1936 | yes |
| 12 | aikit | 26 | 289 | 188 | 60 (exit 1) | 60 | 1316 | 1853 | yes | 1987 | yes |

12 of 12 tasks fit the ceiling; 12 of 12 with the statement.
VERDICT: PASS — fitceiling: 12 tasks measured
