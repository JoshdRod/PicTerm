package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish"
	"github.com/charmbracelet/wish/activeterm"
	wishbt "github.com/charmbracelet/wish/bubbletea"

	"github.com/JoshdRod/PicTerm/internal/config"
	"github.com/JoshdRod/PicTerm/internal/hub"
)

// SessionParams supplies everything a per-session Bubble Tea model needs
// without leaking SSH transport internals into the TUI layer.
type SessionParams struct {
	Client        *hub.Client
	InitialUsers  []string
	Renderer      *lipgloss.Renderer
	Width         int
	Height        int
	MaxTextLength int
}

// ModelFactory constructs the Bubble Tea model for a newly connected SSH session.
type ModelFactory func(params SessionParams) tea.Model

// Server embeds an SSH-2 server and bridges each interactive SSH session into
// the shared in-memory Hub with zero IPC.
type Server struct {
	cfg          config.Config
	hub          *hub.Hub
	limiter      *ConnLimiter
	logger       *slog.Logger
	modelFactory ModelFactory
	sshServer    *ssh.Server
	sessionsWg   sync.WaitGroup
}

// New creates and configures an embedded SSH Server.
func New(cfg config.Config, h *hub.Hub, logger *slog.Logger, factory ModelFactory) (*Server, error) {
	if h == nil {
		return nil, errors.New("hub cannot be nil")
	}
	if factory == nil {
		return nil, errors.New("model factory cannot be nil")
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	if dir := filepath.Dir(cfg.HostKeyPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create host key directory %q: %w", dir, err)
		}
	}

	s := &Server{
		cfg:          cfg,
		hub:          h,
		limiter:      NewConnLimiter(cfg.MaxConnections, cfg.MaxConnsPerIP),
		logger:       logger,
		modelFactory: factory,
	}

	// wish.WithMiddleware composes first-to-last, so the LAST middleware runs FIRST.
	opts := []ssh.Option{
		wish.WithAddress(cfg.Addr()),
		wish.WithHostKeyPath(cfg.HostKeyPath),
		wish.WithVersion("PicTerm"),
		wish.WithMiddleware(
			wishbt.Middleware(s.bubbleTeaHandler),
			hubSessionMiddleware(s.hub, s.logger),
			activeterm.Middleware(),
			connLimitMiddleware(s.limiter, s.logger),
			loggingMiddleware(s.logger),
			trackSessionMiddleware(&s.sessionsWg),
			recoverMiddleware(s.logger),
		),
	}
	if cfg.IdleTimeout > 0 {
		opts = append(opts, wish.WithIdleTimeout(cfg.IdleTimeout))
	}

	sshSrv, err := wish.NewServer(opts...)
	if err != nil {
		return nil, fmt.Errorf("create ssh server: %w", err)
	}
	s.sshServer = sshSrv
	return s, nil
}

// Run binds the configured TCP address synchronously (so bind errors return
// immediately) and serves SSH connections until ctx is canceled, then drains
// active sessions within the configured ShutdownTimeout.
func (s *Server) Run(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	ln, err := net.Listen("tcp", s.cfg.Addr())
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.cfg.Addr(), err)
	}
	s.logger.Info("picterm ssh server listening", "addr", ln.Addr().String(), "host_key", s.cfg.HostKeyPath)
	return s.ServeContext(ctx, ln)
}

// ServeContext serves SSH connections on ln until ctx is canceled or Serve fails,
// then gracefully drains active sessions before returning.
func (s *Server) ServeContext(ctx context.Context, ln net.Listener) error {
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- s.Serve(ln)
	}()

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
		s.logger.Info("shutdown requested, draining sessions", "timeout", s.cfg.ShutdownTimeout)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.cfg.ShutdownTimeout)
		defer cancel()

		if err := s.Shutdown(shutdownCtx); err != nil {
			s.logger.Warn("graceful shutdown timed out; forced close", "error", err)
		}
		err := <-serveErr
		if err == nil {
			s.logger.Info("picterm stopped cleanly")
		}
		return err
	}
}

// ListenAndServe binds the configured TCP address and serves SSH connections until shutdown.
func (s *Server) ListenAndServe() error {
	ln, err := net.Listen("tcp", s.cfg.Addr())
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.cfg.Addr(), err)
	}
	s.logger.Info("picterm ssh server listening", "addr", ln.Addr().String(), "host_key", s.cfg.HostKeyPath)
	return s.Serve(ln)
}

// Serve accepts SSH connections on the provided listener until shutdown.
func (s *Server) Serve(ln net.Listener) error {
	err := s.sshServer.Serve(ln)
	if err != nil && !errors.Is(err, ssh.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown stops accepting new SSH connections, closes the Hub (causing active
// TUI sessions to restore client terminals and exit cleanly), waits for active
// sessions to drain within ctx's deadline, and closes any lingering idle SSH sockets.
func (s *Server) Shutdown(ctx context.Context) error {
	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- s.sshServer.Shutdown(ctx)
	}()

	s.hub.Close()

	sessionsDrained := make(chan struct{})
	go func() {
		s.sessionsWg.Wait()
		close(sessionsDrained)
	}()

	var drainErr error
	select {
	case <-sessionsDrained:
		// All interactive sessions exited cleanly; close any lingering TCP sockets
		// (e.g. multiplexed or programmatic SSH clients kept open after shell exit).
		_ = s.sshServer.Close()
	case <-ctx.Done():
		drainErr = ctx.Err()
		_ = s.sshServer.Close()
	}

	sshErr := <-shutdownDone
	if drainErr != nil {
		return drainErr
	}
	if sshErr != nil && !errors.Is(sshErr, net.ErrClosed) {
		return sshErr
	}
	return nil
}

// Limiter returns the server's active connection limiter (useful for metrics/tests).
func (s *Server) Limiter() *ConnLimiter {
	return s.limiter
}

func (s *Server) bubbleTeaHandler(sess ssh.Session) (tea.Model, []tea.ProgramOption) {
	state, ok := getHubSessionState(sess)
	if !ok {
		s.logger.Error("missing hub session state in context", "user", sess.User())
		return nil, nil
	}

	pty, _, _ := sess.Pty()
	width, height := pty.Window.Width, pty.Window.Height
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}

	model := s.modelFactory(SessionParams{
		Client:        state.client,
		InitialUsers:  state.initialUsers,
		Renderer:      wishbt.MakeRenderer(sess),
		Width:         width,
		Height:        height,
		MaxTextLength: s.cfg.MaxTextLength,
	})

	return model, []tea.ProgramOption{
		tea.WithAltScreen(),
	}
}
