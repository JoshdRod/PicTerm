# PicTerm

Pictochat in the Terminal — a single-binary, zero-IPC Go server embedding an SSH-2 server (`wish`) and per-session `bubbletea` clients sharing an in-memory room hub.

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

All options support CLI flags and `PICTERM_*` environment variables (precedence: flags > env > defaults):

| Flag | Env Var | Default | Description |
|---|---|---|---|
| `--host` | `PICTERM_HOST` | `0.0.0.0` | Listen host/IP |
| `--port` | `PICTERM_PORT` | `2222` | Listen TCP port |
| `--host-key` | `PICTERM_HOST_KEY` | `.ssh/picterm_ed25519` | SSH host key path (auto-generated if missing) |
| `--max-conns` | `PICTERM_MAX_CONNS` | `128` | Maximum total concurrent SSH sessions |
| `--max-conns-per-ip` | `PICTERM_MAX_CONNS_PER_IP` | `8` | Maximum concurrent SSH sessions per IP |
| `--idle-timeout` | `PICTERM_IDLE_TIMEOUT` | `15m` | Disconnect idle sessions after duration (`0` disables) |
| `--shutdown-timeout` | `PICTERM_SHUTDOWN_TIMEOUT` | `5s` | Graceful shutdown drain timeout |
| `--rate-limit` | `PICTERM_RATE_LIMIT` | `2` | Sustained messages/sec per user (`0` disables) |
| `--rate-burst` | `PICTERM_RATE_BURST` | `5` | Message burst allowance per user |
| `--max-text-len` | `PICTERM_MAX_TEXT_LEN` | `500` | Max characters per text message |
| `--max-canvas-width` | `PICTERM_MAX_CANVAS_WIDTH` | `128` | Max canvas width |
| `--max-canvas-height` | `PICTERM_MAX_CANVAS_HEIGHT` | `64` | Max canvas height |
| `--max-canvas-bytes` | `PICTERM_MAX_CANVAS_BYTES` | `16384` | Max canvas payload bytes |
| `--client-queue-size` | `PICTERM_CLIENT_QUEUE_SIZE` | `64` | Outbound event buffer per client |
| `--log-level` | `PICTERM_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

## Architecture

- `cmd/picterm` — Entrypoint, flag/env config loading, graceful `SIGINT`/`SIGTERM` shutdown.
- `internal/config` — Flag + env config parsing and validation.
- `internal/hub` — Pure in-memory single-room pub/sub broker (no SSH/TUI dependencies): handle sanitization & disambiguation, extensible `Message` + `Canvas` validation, per-user token-bucket rate limiting, and non-blocking fan-out with slow-consumer eviction.
- `internal/server` — Embedded `wish` SSH-2 server with panic recovery, structured logging, global/per-IP connection caps, PTY enforcement, and Bubble Tea session bridging.
- `internal/tui` — Minimal stub Bubble Tea client for verifying end-to-end live broadcasting over SSH

## TODOs

 - Replace the TUI stub with the actual implementation.
