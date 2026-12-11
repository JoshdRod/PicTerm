package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/JoshdRod/PicTerm/internal/config"
	"github.com/JoshdRod/PicTerm/internal/hub"
	"github.com/JoshdRod/PicTerm/internal/server"
	"github.com/JoshdRod/PicTerm/internal/tui"
)

func main() {
	cfg := config.Default()

	flag.StringVar(&cfg.Host, "host", cfg.Host, "Host/IP address to listen on")
	flag.IntVar(&cfg.Port, "port", cfg.Port, "TCP port to listen on (0-65535)")
	flag.StringVar(&cfg.HostKeyPath, "host-key", cfg.HostKeyPath, "Path to SSH ed25519 host private key; auto-generated if missing")
	flag.IntVar(&cfg.MaxConnections, "max-conns", cfg.MaxConnections, "Maximum total concurrent SSH sessions")
	flag.IntVar(&cfg.MaxConnsPerIP, "max-conns-per-ip", cfg.MaxConnsPerIP, "Maximum concurrent SSH sessions per IP")
	flag.DurationVar(&cfg.IdleTimeout, "idle-timeout", cfg.IdleTimeout, "Disconnect idle SSH sessions after this duration (0 disables)")
	flag.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", cfg.ShutdownTimeout, "Graceful shutdown timeout")
	flag.Float64Var(&cfg.RateLimitPerSec, "rate-limit", cfg.RateLimitPerSec, "Sustained messages per second per user (0 disables)")
	flag.IntVar(&cfg.RateLimitBurst, "rate-burst", cfg.RateLimitBurst, "Burst messages allowed per user")
	flag.IntVar(&cfg.MaxTextLength, "max-text-len", cfg.MaxTextLength, "Maximum runes per text message")
	flag.IntVar(&cfg.MaxCanvasWidth, "max-canvas-width", cfg.MaxCanvasWidth, "Maximum canvas width")
	flag.IntVar(&cfg.MaxCanvasHeight, "max-canvas-height", cfg.MaxCanvasHeight, "Maximum canvas height")
	flag.IntVar(&cfg.MaxCanvasBytes, "max-canvas-bytes", cfg.MaxCanvasBytes, "Maximum canvas payload size in bytes")
	flag.IntVar(&cfg.ClientQueueSize, "client-queue-size", cfg.ClientQueueSize, "Buffered outbound event queue size per client")
	flag.TextVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Log level: debug, info, warn, error")
	flag.Parse()

	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "picterm: unexpected positional arguments: %v\n", flag.Args())
		os.Exit(1)
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "picterm: invalid config: %v\n", err)
		os.Exit(1)
	}

	if err := run(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "picterm: %v\n", err)
		os.Exit(1)
	}
}

func run(cfg config.Config) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))

	roomHub := hub.New(hub.Options{
		MaxClients:      cfg.MaxConnections,
		ClientQueueSize: cfg.ClientQueueSize,
		RateLimitPerSec: cfg.RateLimitPerSec,
		RateLimitBurst:  cfg.RateLimitBurst,
		Limits: hub.PayloadLimits{
			MaxTextLength:   cfg.MaxTextLength,
			MaxCanvasWidth:  cfg.MaxCanvasWidth,
			MaxCanvasHeight: cfg.MaxCanvasHeight,
			MaxCanvasBytes:  cfg.MaxCanvasBytes,
		},
		OnEvict: func(name string) {
			logger.Warn("evicted slow client", "handle", name)
		},
	})

	modelFactory := func(p server.SessionParams) tea.Model {
		return tui.New(tui.Params{
			Client:        p.Client,
			Publisher:     roomHub,
			InitialUsers:  p.InitialUsers,
			Renderer:      p.Renderer,
			Width:         p.Width,
			Height:        p.Height,
			MaxTextLength: p.MaxTextLength,
		})
	}

	srv, err := server.New(cfg, roomHub, logger, modelFactory)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return srv.Run(ctx)
}
