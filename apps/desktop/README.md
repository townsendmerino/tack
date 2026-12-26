# apps/desktop

Cross-platform native GPU desktop client for `tack`, built in pure Go on Wails v3.2 **FluidUI** (`CGO_ENABLED=0 -tags purego`).

It lives in its own nested Go module (`github.com/townsendmerino/tack/apps/desktop`) and imports only `tack`'s client-safe leaf packages (`internal/proto`, `internal/config`, `internal/commands`, `internal/proc`), keeping `tackd`'s root module and no-cgo release binary unaffected.

## Build & Run

```sh
cd apps/desktop

# Run against your configured ~/.config/tack/config.toml (auto-spawns tack daemon if needed):
CGO_ENABLED=0 GOWORK=off go run -tags purego .

# Production build (strips dev WAILS_SHOT / WAILS_FLUIDUI_MCP endpoints):
CGO_ENABLED=0 GOWORK=off go build -ldflags="-s -w" -tags "purego production" -o tack-desktop .

# Cross-build Linux amd64 binary from macOS (requires GTK 4.12+ at runtime on Linux):
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOWORK=off go build -ldflags="-s -w" -tags "purego production" -o tack-desktop-linux .
```

## Preview Against `tack daemon --fake`

```sh
CGO_ENABLED=0 go run ./cmd/tack daemon --fake apps/desktop/testdata/sessions -state-dir /tmp/tk-fake
cd apps/desktop && CGO_ENABLED=0 GOWORK=off go run -tags purego . -state-dir /tmp/tk-fake
```
