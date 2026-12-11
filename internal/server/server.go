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
	"runtime/debug"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish"
	wishbt "github.com/charmbracelet/wish/bubbletea"

	"github.com/JoshdRod/PicTerm/internal/config"
	"github.com/JoshdRod/PicTerm/internal/hub"
)

var (
	// ErrMaxConnections is returned when the global concurrent session limit is reached.
	ErrMaxConnections = errors.New("server is at maximum capacity")
	// ErrMaxConnsPerIP is returned when a single client IP exceeds its concurrent session limit.
	ErrMaxConnsPerIP = errors.New("too many concurrent connections from your IP")
)

// SessionParams supplies everything a per-session Bubble Tea model needs
// without exposing SSH transport details to the TUI layer.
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
	logger       *slog.Logger
	modelFactory ModelFactory
	sshServer    *ssh.Server
	sessionsWg   sync.WaitGroup

	// Global and per-IP concurrent session tracking.
	connMu    sync.Mutex
	connTotal int
	connPerIP map[string]int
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
		logger:       logger,
		modelFactory: factory,
		connPerIP:    make(map[string]int),
	}

	opts := []ssh.Option{
		wish.WithAddress(cfg.Addr()),
		wish.WithHostKeyPath(cfg.HostKeyPath),
		wish.WithVersion("PicTerm"),
		func(srv *ssh.Server) error {
			srv.Handler = s.handleSession
			return nil
		},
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

// Run binds the configured TCP address synchronously (returning bind errors
// immediately) and serves SSH connections until ctx is canceled.
func (s *Server) Run(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	ln, err := net.Listen("tcp", s.cfg.Addr())
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.cfg.Addr(), err)
	}
	s.logger.Info("picterm ssh server listening", "addr", ln.Addr().String(), "host_key", s.cfg.HostKeyPath)
	return s.Serve(ctx, ln)
}

// Serve accepts SSH connections on ln until ctx is canceled or Serve fails,
// then gracefully drains active sessions before returning.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	serveErr := make(chan error, 1)
	go func() {
		err := s.sshServer.Serve(ln)
		if errors.Is(err, ssh.ErrServerClosed) {
			err = nil
		}
		serveErr <- err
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

// handleSession runs the full lifecycle for one incoming SSH session top-to-bottom.
func (s *Server) handleSession(sess ssh.Session) {
	s.sessionsWg.Add(1)
	defer s.sessionsWg.Done()

	start := time.Now()
	remote := sess.RemoteAddr().String()
	pty, windowChanges, hasPty := sess.Pty()

	s.logger.Info("ssh session connected",
		"user", sess.User(),
		"remote", remote,
		"pty", hasPty,
		"term", pty.Term,
		"width", pty.Window.Width,
		"height", pty.Window.Height,
	)
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("panic in ssh session",
				"panic", r,
				"user", sess.User(),
				"remote", remote,
				"stack", string(debug.Stack()),
			)
			wish.Fatalln(sess, "internal server error")
		}
		s.logger.Info("ssh session disconnected",
			"user", sess.User(),
			"remote", remote,
			"duration", time.Since(start).Round(time.Millisecond),
		)
	}()

	// 1. Enforce global and per-IP concurrent session caps.
	release, err := s.acquireConn(remote)
	if err != nil {
		s.logger.Warn("ssh session rejected", "remote", remote, "user", sess.User(), "reason", err.Error())
		wish.Fatalln(sess, "Connection rejected:", err.Error())
		return
	}
	defer release()

	// 2. Require an interactive terminal (reject non-PTY exec like `ssh host ls`).
	if !hasPty {
		wish.Fatalln(sess, "Requires an interactive terminal (PTY).")
		return
	}

	// 3. Join the shared in-memory Hub.
	client, users, err := s.hub.Join(sess.User())
	if err != nil {
		msg := "Unable to join PicTerm right now."
		if errors.Is(err, hub.ErrRoomFull) {
			msg = "PicTerm is currently full. Please try again later."
		} else if errors.Is(err, hub.ErrHubClosed) {
			msg = "PicTerm server is shutting down."
		}
		s.logger.Warn("ssh session failed to join hub", "remote", remote, "user", sess.User(), "error", err)
		wish.Fatalln(sess, msg)
		return
	}
	defer s.hub.Leave(client)

	// 4. Construct and run the per-session Bubble Tea TUI bound directly to this SSH stream.
	width, height := pty.Window.Width, pty.Window.Height
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}

	model := s.modelFactory(SessionParams{
		Client:        client,
		InitialUsers:  users,
		Renderer:      wishbt.MakeRenderer(sess),
		Width:         width,
		Height:        height,
		MaxTextLength: s.cfg.MaxTextLength,
	})

	opts := append(wishbt.MakeOptions(sess), tea.WithAltScreen())
	program := tea.NewProgram(model, opts...)

	ctx, cancel := context.WithCancel(sess.Context())
	defer cancel()
	go func() {
		for {
			select {
			case <-ctx.Done():
				program.Quit()
				return
			case w := <-windowChanges:
				program.Send(tea.WindowSizeMsg{Width: w.Width, Height: w.Height})
			}
		}
	}()

	if _, err := program.Run(); err != nil {
		s.logger.Debug("tui exited with error", "handle", client.Name, "error", err)
	}
	program.Kill()
}

func (s *Server) acquireConn(remoteAddr string) (func(), error) {
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		ip = remoteAddr
	}

	s.connMu.Lock()
	defer s.connMu.Unlock()

	if s.cfg.MaxConnections > 0 && s.connTotal >= s.cfg.MaxConnections {
		return nil, ErrMaxConnections
	}
	if s.cfg.MaxConnsPerIP > 0 && s.connPerIP[ip] >= s.cfg.MaxConnsPerIP {
		return nil, ErrMaxConnsPerIP
	}

	s.connTotal++
	s.connPerIP[ip]++

	var once sync.Once
	return func() {
		once.Do(func() {
			s.connMu.Lock()
			defer s.connMu.Unlock()
			s.connTotal--
			if s.connPerIP[ip] <= 1 {
				delete(s.connPerIP, ip)
			} else {
				s.connPerIP[ip]--
			}
		})
	}, nil
}
