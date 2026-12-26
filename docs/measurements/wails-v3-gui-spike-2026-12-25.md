<!-- citations-at: d74dd49 -->
# Wails v3.2 GUI Spike: FluidUI vs. System WebView on macOS 26 and `nobara`

**Date:** 2026-12-25
**Spike branch:** `spike/wails-v3-gui` (`2195a9d`: `apps/fluidspike`, `apps/webviewspike`)
**Question:** Can Wails v3 (`github.com/wailsapp/wails/v3@v3.2.0`), built with `CGO_ENABLED=0 -tags purego`, replace both P4's planned SwiftUI app (`DESIGN.md` §11) and post-P5's planned Linux Qt/MyGo app (`DESIGN.md` §18) — and between Wails v3.2's pure-Go GPU toolkit (**FluidUI**) and its core **System WebView** (`WKWebView` / `WebKit2GTK`), which trade-offs govern `DESIGN.md` §11.9's performance and memory budgets and §18's `nobara` scroll gate?

---

## 1. Environments & Method

- **Mac:** Apple M1 Pro, 16 GB unified memory (`hw.memsize = 17179869184`), macOS 26.7.3 (`25G342`), Go 1.27.5 (`darwin/arm64`).
- **`nobara`:** Ryzen 7 3700X, NVIDIA GeForce RTX 2070 SUPER (`8,192 MiB` VRAM, driver `620.70.06`), Nobara Linux 44 (`7.3.4-202.nobara.fc44.x86_64`), KDE Plasma Wayland (`kwin_wayland` on `wayland-1`), `gtk4-4.22.5-2.fc44`, `webkit2gtk4.1-2.54.2-1.fc44` (`webkitgtk6.0` is **not** installed by default on this box).
  - Run under `timing_lock.py run --shared` after `cuda-device-suite` finished, with `goinfer-serve-v0.24.1` holding `Qwen3.6-35B-A3B` (`q4_k_m`, `-ctx 32768 -backend cuda -moe-cache-experts`, **`6,804 MiB` VRAM** resident on the `8,192 MiB` card; global desktop + model baseline **`7,383–7,389 MiB`**).
- **Matched client workloads (`apps/fluidspike` and `apps/webviewspike`):**
  - Both are isolated nested Go modules importing **only** `github.com/townsendmerino/tack/internal/proto` over a thin Unix-socket JSON-RPC 2.0 client (`initialize` with `client.token` and `attended: true`, `session/list`, `session/subscribe`, `session/prompt`, `permission/respond`), implementing `DESIGN.md` §11.2's 3-pane layout (sessions sidebar + `ken`/server status dots, header with window meter + scrolling transcript + multi-line composer, and Context/Activity inspector tabs).
  - **Live session:** `tack daemon --fake` seeded with `apps/fluidspike/testdata/sessions` (thinking rows, exploration `WorkGroup`, unfolded diff card, settled approval card, tool call, Markdown summary, and live composer prompt round-trip).
  - **Synthetic stress transcripts (`120`, `500`, `2,000` mixed blocks):** repeating 6-block cycle of user message, collapsible reasoning, collapsible `WorkGroup` (`search` + `read`), unfolded 9-line Go diff card, `bash` `go test` card, and assistant reply with fenced Go code (`~176k–186k` logical pixels tall at `2,000` blocks).
  - **WebView memory accounting:** sums the Go host process **plus every out-of-process WebKit helper** (`com.apple.WebKit.WebContent`, `WebKit.GPU`, `WebKit.Networking` via `vmmap -summary` physical footprint on macOS; `WebKitWebProcess` and `WebKitNetworkProcess` via `/proc/<pid>/smaps_rollup` PSS on Linux).

---

## 2. Build, `CGO_ENABLED=0`, and Link Audit

All binaries compiled on macOS (`darwin/arm64`) with `CGO_ENABLED=0`:

| Target | Build Flags | Warm Build | Stripped Size (`-s -w`) | Unstripped | Link / Runtime Notes |
|---|---|---:|---:|---:|---|
| **FluidUI (`darwin/arm64`)** | `-tags "purego production"` | 1.88 s (`5.9 s` prod) | **30.0 MB** | 41 MB | `otool -L`: only `libSystem.B`, `libresolv.9`, `CoreFoundation`, `Security` |
| **WebView (`darwin/arm64`)** | `-tags "purego production"` | **0.62 s** | **9.2 MB** | 13 MB | `otool -L`: only `libSystem.B`, `libresolv.9`, `CoreFoundation`, `Security` |
| **FluidUI (`linux/amd64`, cross-built on Mac)** | `-tags purego` | 9.85 s | **36.0 MB** | 44 MB | Zero C toolchain/Docker; `dlopen`s `libgtk-4.so.1` (pre-installed on `nobara`) |
| **WebView (`linux/amd64`, cross-built on Mac)** | `-tags "purego gtk3"` | **1.66 s** | **12.0 MB** | 15 MB | Zero C toolchain/Docker; `dlopen`s `libgtk-3` + `libwebkit2gtk-4.1.so.0` (pre-installed on `nobara`; default GTK4 `libwebkitgtk-6.0` was not installed) |

`go version -m` on both `-tags "purego production"` binaries confirms neither links any `tackd`-only dependency (`modernc.org/sqlite`, `go-git`, `go.starlark.net`, `ken`, `internal/sandbox`) nor Wails's CLI/build packages (`golang.org/x/tools`, `nfpm`, `task`, `modelcontextprotocol/go-sdk`).

---

## 3. Mac M1 Pro (16 GB, macOS 26.7.3) Side-by-Side Results

Budgets under test (`DESIGN.md` §11.9): launch to interactive `< 1,000 ms`, frame budget `< 16 ms` (`60 Hz`), `2,000`-block smooth scroll, `< 300 MB` app memory.

| Arm & Scale | Launch → First Paint | Scroll FPS | Frame / Draw Pacing | Total RSS (after scroll) | macOS Physical Footprint | Verdict vs. §11.9 |
|---|---:|---:|---|---:|---:|---|
| **FluidUI** — live `daemon --fake` (~10 blocks + prompt round-trip) | **174 ms** | **110.3 FPS** | `draw_cpu_ms` p50 `3.22 ms`, p95 `3.68 ms`; `interval_ms` p50 `8.31 ms`, p95 `9.71 ms` (`1.3%` > 60 Hz) | 234.9 MB | **337.7 MB** (`49.2 MB` `IOSurface`) | Fast; footprint slightly > 300 MB |
| **FluidUI** — `120` blocks (`MessageScroller`) | 220 ms | 25.1 FPS | `draw_cpu_ms` p50 **`15.29 ms`**, p95 **`17.98 ms`**; `interval_ms` p50 `25.98 ms` | 282.8 MB | 394.3 MB | Borderline at 120 blocks |
| **FluidUI** — `500` blocks (`MessageScroller`) | 593 ms | **1.2 FPS** | `draw_cpu_ms` p50 **`84.87 ms`**, p95 **`89.89 ms`** | 467.7 MB | **546.5 MB** | **FAIL** (unvirtualized) |
| **FluidUI** — `2,000` blocks (`MessageScroller`) | **~12,000 ms** | **Stalled** | > 2.2 s frame gap during scroll | 1,101.6 MB | **1,100 MB** | **FAIL** (unvirtualized) |
| **FluidUI** — `2,000` rows (`InspectorList` virtualized control) | **215 ms** | **117.4 FPS** | `draw_cpu_ms` p50 **`0.50 ms`**, p95 **`1.24 ms`**; `interval_ms` p50 `8.37 ms`, p95 `9.31 ms` (`1.0%` > 60 Hz) | 218.1 MB | **304.1 MB** (`49.2 MB` `IOSurface`) | Smooth (uniform-height rows only) |
| **WebView (`WKWebView`)** — live `daemon --fake` (~10 blocks + prompt round-trip) | **663 ms** | **60.0 FPS** | `interval_ms` p50 `17 ms`, p95 `18 ms`, max `22 ms` (60 Hz vsync, 1 ms timer rounding) | 212.6 MB (4 procs) | **123.8 MB** (Go `33.9` + WebContent `55.1` + GPU `29.0` + Net `5.8`) | **PASS** (2.7× lower footprint) |
| **WebView (`WKWebView`)** — `120` blocks | **510 ms** | **60.5 FPS** | `interval_ms` p50 `17 ms`, p95 `18 ms`, max `20 ms` | 212.8 MB (4 procs) | **149.0 MB** (4 procs) | **PASS** |
| **WebView (`WKWebView`)** — `500` blocks | **528 ms** | **60.3 FPS** | `interval_ms` p50 `17 ms`, p95 `18 ms`, max `22 ms` | 238.4 MB (4 procs) | **123.0 MB** (4 procs) | **PASS** |
| **WebView (`WKWebView`)** — `2,000` blocks (plain DOM, `176k px`) | **616 ms** (`254 ms` DOM) | **60.0 FPS** | `interval_ms` p50 **`17 ms`**, p95 **`17 ms`**, max **`17 ms`** (0 dropped frames) | 328.1 MB (4 procs) | **222.0 MB** (Go `40.0` + WebContent `142.2` + GPU `34.2` + Net `5.6`) | **PASS** |
| **WebView (`WKWebView`)** — `2,000` blocks (`content-visibility: auto`, `185k px`) | **544 ms** (`159 ms` DOM) | **60.0 FPS** | `interval_ms` p50 **`17 ms`**, p95 **`17 ms`**, max **`18 ms`** (0 dropped frames) | 304.5 MB (4 procs) | **210.2 MB** (Go `41.8` + WebContent `116.0` + GPU `47.0` + Net `5.4`) | **PASS** |

---

## 4. `nobara` (KDE Wayland + RTX 2070 SUPER 8 GB + `goinfer-serve` 35B @ 32k) Side-by-Side Results

Baseline VRAM before opening GUI windows: **`7,383–7,389 MiB` / `8,192 MiB`** (`goinfer-serve` = `6,804 MiB`, `plasmashell` = `135 MiB`, `kwin_wayland` = `117 MiB`, `spectacle` = `61 MiB`).

| Arm & Scale on `nobara` | Launch → First Paint | Scroll FPS | Frame / Draw Pacing | Linux PSS / RSS (all procs) | Process GPU VRAM (`nvidia-smi pmon` / global delta) | Verdict vs. §18 & `G4` |
|---|---:|---:|---|---:|---:|---|
| **FluidUI (GTK 4.22 + OpenGL)** — off-screen `WAILS_SHOT` (`1280×820`) | `349 ms` tree (`build_ms=0`) | — | Rendered cleanly on `NVIDIA GeForce RTX 2070 SUPER` OpenGL | — | Coexists with 35B | **PASS** |
| **FluidUI** — `120` / `500` blocks (`MessageScroller`) | 852 ms (`500` blocks) | **Timed out** | MCP `input` scroll timed out (> 20 s) on unvirtualized `MessageScroller` | 216.5–254.1 MB PSS (`229–267 MB` RSS) | **`14 MiB`** (`+15 MiB` global -> `7,398 MiB`) | **FAIL** (unvirtualized scroll) |
| **FluidUI** — `2,000` rows (`InspectorList` virtualized control) | **367 ms** | **59.9 FPS** | `draw_cpu_ms` p50 **`0.59 ms`**, p95 **`1.30 ms`**, max `3.09 ms`; `interval_ms` p50 `16.72 ms`, p95 `17.53 ms` | **376.9 MB PSS** (`416.7 MB` RSS) | **`73 MiB`** (`+82 MiB` global -> `7,465 / 8,192 MiB`) | Smooth when virtualized; zero CUDA OOM |
| **WebView (`gtk3` + `WebKit2GTK 4.1`)** — live `daemon --fake` (+ prompt round-trip) | **429 ms** (`206 ms` DOM) | **62.1 FPS** | `interval_ms` p50 **`16 ms`**, p95 **`17 ms`**, max **`17 ms`** | **313.3 MB PSS** (`441.6 MB` RSS, 3 procs) | **`2 MiB`** (`+0–3 MiB` global) | **PASS** |
| **WebView (`WebKit2GTK 4.1`)** — `120` blocks | **709 ms** | **62.2 FPS** | `interval_ms` p50 `16 ms`, p95 `17 ms`, max `34 ms` | **316.2 MB PSS** (`442.0 MB` RSS, 3 procs) | **`2 MiB`** (`+9 MiB` global -> `7,392 MiB`) | **PASS** |
| **WebView (`WebKit2GTK 4.1`)** — `500` blocks | **502 ms** | **62.3 FPS** | `interval_ms` p50 `16 ms`, p95 `17 ms`, max `18 ms` | **330.7 MB PSS** (`457.4 MB` RSS, 3 procs) | **`2 MiB`** (`+3 MiB` global -> `7,392 MiB`) | **PASS** |
| **WebView (`WebKit2GTK 4.1`)** — `2,000` blocks (plain DOM, `182k px`) | **753 ms** (`531 ms` DOM) | **62.5 FPS** | `interval_ms` p50 **`16 ms`**, p95 **`17 ms`**, p99 **`18 ms`**, max **`18 ms`** | **390.0 MB PSS** (`516.7 MB` RSS: Go `166.5` + WebContent `184.0` + Net `39.5` PSS) | **`2 MiB`** (`+3 MiB` global -> `7,392 / 8,192 MiB`) | **PASS** (§18 scroll gate cleared) |
| **WebView (`WebKit2GTK 4.1`)** — `2,000` blocks (`content-visibility: auto`, `186k px`) | **523 ms** (`290 ms` DOM) | **61.8 FPS** | `interval_ms` p50 **`16 ms`**, p95 **`17 ms`**, p99 **`23 ms`**, max **`23 ms`** | **375.6 MB PSS** (`502.1 MB` RSS, 3 procs) | **`2 MiB`** (`+3 MiB` global -> `7,392 / 8,192 MiB`) | **PASS** |

---

## 5. Additional Findings

1. **Linux runtime dependency mismatch on stock Fedora/Nobara KDE:** Wails v3 WebView defaults to `GTK4 + WebKitGTK 6.0` (`libwebkitgtk-6.0.so`), which is **not** installed out of the box on `nobara` (`fc44`), whereas `gtk4` (`4.22.5`) and `webkit2gtk4.1` (`2.54.2`, GTK3) **are** pre-installed. FluidUI uses `GTK4 + OpenGL` directly (`libgtk-4.so.1`) and runs out of the box on `nobara`.
2. **SSH/systemd portal caveat for GTK4 on Linux:** Launching a GTK4 window without `DBUS_SESSION_BUS_ADDRESS` set waits ~25 s for `xdg-desktop-portal`; normal desktop launches have the session bus and start in `~350–430 ms`.
3. **`tack daemon --fake` sandbox gap (`cmd/tack/fake.go:runFakeDaemon`):** `runFakeDaemon` constructs `core.Options` with `Sandbox: nil`, so `session/subscribe` refuses recorded fixtures whose `session.created` mode is `ask`, `edits`, or `auto`.

---

## 6. Follow-Up Verification: Windowed `MessageScroller` in `apps/desktop` (`ADR-015`)

Following the owner's decision (`ADR-015`) to build `apps/desktop` on Wails v3.2 FluidUI with explicit tail windowing (`DefaultMountTail = 42`, `PageStep = 30` via `MessageScroller.Prepend`), `TestDesktopWindowed2000BlockPerfAndShot` measured a `2,000`-block session on M1 Pro (macOS 26.7.3) across down/up scrolling and a live `Prepend` (`42 -> 72` mounted blocks):

| Metric (`apps/desktop` `-stress 2000 -mount-tail 42`) | Unvirtualized Spike (`2,000` blocks) | Windowed `apps/desktop` (`42 -> 72` mounted of `2,000`) | `DESIGN.md` §11.9 Target |
|---|---:|---:|---|
| **Launch to interactive** | ~12,000 ms | **223 ms** | `< 1,000 ms` (**PASS**) |
| **Scroll + live `Prepend` FPS** | Stalled | **106.3 FPS** | 60+ FPS (**PASS**) |
| **`draw_cpu_ms` (p50 / p95 / max)** | > 2,200 ms stall | **2.72 ms / 3.56 ms / 4.52 ms** | `<= 16.0 ms` (**PASS**) |
| **`interval_ms` (p50 / p95)** | Stalled | **8.41 ms / 15.80 ms** | `<= 16.7 ms` (**PASS**) |
| **macOS physical footprint (`proc.Footprint`)** | 1,100 MB | **356.4 MB** (`31 MB` stripped binary) | Bounded tail |
