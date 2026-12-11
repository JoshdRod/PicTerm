package main

import (
	"context"
	"errors"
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
	if err := run(os.Args[1:], os.Getenv); err != nil {
		fmt.Fprintf(os.Stderr, "picterm: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, getenv func(string) string) error {
	cfg, err := config.Load(args, getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(os.Stderr, "Usage: picterm [flags]\n\nFlags:\n"+config.UsageText())
			return nil
		}
		return err
	}

	logLevel, err := cfg.ParseLogLevel()
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: logLevel,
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

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("shutdown signal received, draining sessions", "timeout", cfg.ShutdownTimeout)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()

		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Warn("graceful shutdown timed out; forced close", "error", err)
		}
		// Wait for ListenAndServe goroutine to return.
		if err := <-errCh; err != nil {
			return err
		}
		logger.Info("picterm stopped cleanly")
		return nil
	}
}
