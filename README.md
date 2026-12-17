# PicTerm

Pictochat in the Terminal — a single-binary, zero-IPC Go server embedding an SSH-2 server (`wish`) and per-session `bubbletea` clients sharing an in-memory room hub.

## Demo

https://github.com/user-attachments/assets/a67dcc06-192f-40b3-b42e-771957df3b4b

## Quick Start

Build and run the single binary:

```bash
go build -o picterm ./cmd/picterm
./picterm
```

On first launch, `picterm` auto-generates an ed25519 host key at `.ssh/picterm_ed25519` and listens on `:2222`.

Connect from two separate terminals (no client software required):

```bash
ssh eugene@localhost -p 2222
```

```bash
ssh ame@localhost -p 2222
```

## Configuration

All options are configured via CLI flags (run `./picterm --help` for full usage):

| Flag | Default | Description |
|---|---|---|
| `--host` | `0.0.0.0` | Listen host/IP |
| `--port` | `2222` | Listen TCP port (`0`–`65535`) |
| `--host-key` | `.ssh/picterm_ed25519` | SSH host key path (auto-generated if missing) |
| `--max-conns` | `128` | Maximum total concurrent SSH sessions |
| `--max-conns-per-ip` | `8` | Maximum concurrent SSH sessions per IP |
| `--idle-timeout` | `15m` | Disconnect idle sessions after duration (`0` disables) |
| `--shutdown-timeout` | `5s` | Graceful shutdown drain timeout |
| `--rate-limit` | `2` | Sustained messages/sec per user (`0` disables) |
| `--rate-burst` | `5` | Message burst allowance per user |
| `--max-text-len` | `500` | Max characters per text message |
| `--max-canvas-width` | `128` | Max canvas width |
| `--max-canvas-height` | `64` | Max canvas height |
| `--max-canvas-bytes` | `16384` | Max canvas payload bytes |
| `--client-queue-size` | `64` | Outbound event buffer per client |
| `--log-level` | `info` | `debug`, `info`, `warn`, `error` |

## Architecture

- `cmd/picterm` — Entrypoint, CLI flag parsing (`flag.*Var`), signal handling (`Server.Run`).
- `internal/config` — `Config` struct, defaults, and bounds validation.
- `internal/hub` — Pure in-memory single-room pub/sub broker (no SSH/TUI dependencies): handle sanitization & disambiguation, extensible `Message` + `Canvas` validation, per-user token-bucket rate limiting, and non-blocking fan-out with slow-consumer eviction.
- `internal/server` — Embedded `wish` SSH-2 server with panic recovery, structured logging, global/per-IP connection caps, PTY enforcement, and Bubble Tea session bridging.
- `internal/tui` — Bubble Tea chat client: live text feed and a Pictochat-style drawpad (`Ctrl+D`) whose drawings are sent as `picterm-cells` canvases and rendered inline in the feed.
- `internal/draw` — UI-agnostic drawing canvas: braille (2x4 dots per cell) and character brushes, line interpolation between mouse samples, 256-colour cells, undo.
- `internal/tui/drawpad` — Bubble Tea drawing component (canvas + toolbar + 256-colour picker). Hosts forward key/mouse messages and must enable mouse reporting (`tea.WithMouseCellMotion()`).
- `cmd/picdraw` — Runs the drawpad locally on its own: `go run ./cmd/picdraw`.

## Drawing controls

Scroll the chat with `PgUp`/`PgDn`, `↑`/`↓`, `j`/`k`, or the mouse wheel. In chat, `Ctrl+D` swaps the text input for the drawpad; `Enter` sends the drawing (cropped to what you drew) and `Esc` returns to chat. A sent drawing can be brought back with `u`.

| Input | Action |
|---|---|
| Left drag / right drag | Draw / erase |
| `f` `l` `d` `b` | Brush: fine braille ⣿, line `_/\|`, dots `.:`, block █ |
| `t` then any character | Stamp brush with that character |
| `i` then click | Type text on the canvas (Enter: next line, Backspace, arrows; Esc: stop) |
| `1`–`8` / `⇧1`–`⇧8` | Bright / dim terminal colours |
| `p`, Tab / Shift-Tab | 256-colour picker, step through colours |
| `e`, `[` `]`, `u`, `c` | Eraser, brush size, undo, clear |

## TODOs

 - Replace the TUI stub with the actual implementation.
