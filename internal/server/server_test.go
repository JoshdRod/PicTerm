package server_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	gossh "golang.org/x/crypto/ssh"

	"github.com/JoshdRod/PicTerm/internal/config"
	"github.com/JoshdRod/PicTerm/internal/hub"
	"github.com/JoshdRod/PicTerm/internal/server"
	"github.com/JoshdRod/PicTerm/internal/tui"
)

func TestConnLimiter(t *testing.T) {
	l := server.NewConnLimiter(3, 2)

	r1, err := l.Acquire("10.0.0.1:1001")
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	r2, err := l.Acquire("10.0.0.1:1002")
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	if _, err := l.Acquire("10.0.0.1:1003"); !errors.Is(err, server.ErrMaxConnsPerIP) {
		t.Fatalf("expected ErrMaxConnsPerIP, got %v", err)
	}

	r3, err := l.Acquire("10.0.0.2:2001")
	if err != nil {
		t.Fatalf("acquire 3: %v", err)
	}
	if _, err := l.Acquire("10.0.0.3:3001"); !errors.Is(err, server.ErrMaxConnections) {
		t.Fatalf("expected ErrMaxConnections, got %v", err)
	}

	total, ips := l.Counts()
	if total != 3 || ips != 2 {
		t.Fatalf("expected counts (3, 2), got (%d, %d)", total, ips)
	}

	// Double release is idempotent.
	r1()
	r1()
	r2()
	r3()
	total, ips = l.Counts()
	if total != 0 || ips != 0 {
		t.Fatalf("expected counts (0, 0) after release, got (%d, %d)", total, ips)
	}
}

func startTestServer(t *testing.T, modify func(*config.Config)) (*server.Server, *hub.Hub, string) {
	t.Helper()

	cfg := config.Default()
	cfg.Host = "127.0.0.1"
	cfg.Port = 0
	cfg.HostKeyPath = filepath.Join(t.TempDir(), "ssh", "test_ed25519")
	cfg.ShutdownTimeout = 2 * time.Second
	if modify != nil {
		modify(&cfg)
	}

	room := hub.New(hub.Options{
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
	})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	factory := func(p server.SessionParams) tea.Model {
		return tui.New(tui.Params{
			Client:        p.Client,
			Publisher:     room,
			InitialUsers:  p.InitialUsers,
			Renderer:      p.Renderer,
			Width:         p.Width,
			Height:        p.Height,
			MaxTextLength: p.MaxTextLength,
		})
	}

	srv, err := server.New(cfg, room, logger, factory)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
	}()

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		if err := <-serveErr; err != nil {
			t.Errorf("Serve returned error: %v", err)
		}
	})

	return srv, room, ln.Addr().String()
}

type testSSHClient struct {
	conn   *gossh.Client
	sess   *gossh.Session
	stdin  io.WriteCloser
	mu     sync.Mutex
	output bytes.Buffer
}

func dialInteractiveSSH(t *testing.T, addr, user string) *testSSHClient {
	t.Helper()

	conn, err := gossh.Dial("tcp", addr, &gossh.ClientConfig{
		User:            user,
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	})
	if err != nil {
		t.Fatalf("ssh dial (%s): %v", user, err)
	}

	sess, err := conn.NewSession()
	if err != nil {
		_ = conn.Close()
		t.Fatalf("new session (%s): %v", user, err)
	}

	// Use "dumb" TERM in tests so wish/bubbletea skips the 1s OSC11 background query.
	if err := sess.RequestPty("dumb", 24, 80, gossh.TerminalModes{}); err != nil {
		_ = sess.Close()
		_ = conn.Close()
		t.Fatalf("request pty (%s): %v", user, err)
	}

	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		_ = conn.Close()
		t.Fatalf("stdin pipe (%s): %v", user, err)
	}

	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		_ = conn.Close()
		t.Fatalf("stdout pipe (%s): %v", user, err)
	}

	if err := sess.Shell(); err != nil {
		_ = sess.Close()
		_ = conn.Close()
		t.Fatalf("shell (%s): %v", user, err)
	}

	c := &testSSHClient{conn: conn, sess: sess, stdin: stdin}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				c.mu.Lock()
				c.output.Write(buf[:n])
				c.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()

	t.Cleanup(func() {
		_ = stdin.Close()
		_ = sess.Close()
		_ = conn.Close()
	})
	return c
}

func (c *testSSHClient) waitForOutput(t *testing.T, substr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		got := c.output.String()
		c.mu.Unlock()
		if strings.Contains(got, substr) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	c.mu.Lock()
	got := c.output.String()
	c.mu.Unlock()
	t.Fatalf("timed out waiting for %q in SSH output; got:\n%q", substr, got)
}

func TestEndToEndMultiUserSSHBroadcastAndDisambiguation(t *testing.T) {
	_, room, addr := startTestServer(t, nil)

	alice := dialInteractiveSSH(t, addr, "alice")
	alice.waitForOutput(t, "Connected as alice", 3*time.Second)

	// Connect a second client with the same SSH username -> disambiguated to alice-2.
	alice2 := dialInteractiveSSH(t, addr, "alice")
	alice2.waitForOutput(t, "Connected as alice-2", 3*time.Second)
	alice.waitForOutput(t, "* alice-2 joined", 3*time.Second)

	// Send a message from alice over SSH stdin; both sessions must see it live.
	if _, err := io.WriteString(alice.stdin, "hello picterm\r"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	alice.waitForOutput(t, "hello picterm", 3*time.Second)
	alice2.waitForOutput(t, "hello picterm", 3*time.Second)

	// Quit alice with Ctrl+C and verify alice-2 receives the leave event.
	if _, err := alice.stdin.Write([]byte{0x03}); err != nil {
		t.Fatalf("write ctrl+c: %v", err)
	}
	alice2.waitForOutput(t, "* alice left", 3*time.Second)

	// Wait briefly for alice's session cleanup to settle.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if room.Stats().ConnectedClients == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := room.Stats().ConnectedClients; got != 1 {
		t.Fatalf("expected 1 connected client after alice quit, got %d", got)
	}
}

func TestEndToEndRejectsNonPTYSession(t *testing.T) {
	_, room, addr := startTestServer(t, nil)

	conn, err := gossh.Dial("tcp", addr, &gossh.ClientConfig{
		User:            "script",
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	sess, err := conn.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	defer sess.Close()

	var stderr bytes.Buffer
	sess.Stderr = &stderr
	err = sess.Run("ls")
	if err == nil {
		t.Fatal("expected non-PTY exec session to fail")
	}
	if room.Stats().ConnectedClients != 0 {
		t.Fatalf("non-PTY client should never join hub, got %d", room.Stats().ConnectedClients)
	}
}

func TestEndToEndPerIPConnectionLimit(t *testing.T) {
	_, _, addr := startTestServer(t, func(cfg *config.Config) {
		cfg.MaxConnsPerIP = 1
	})

	first := dialInteractiveSSH(t, addr, "first")
	first.waitForOutput(t, "Connected as first", 3*time.Second)

	// Second connection from 127.0.0.1 should be rejected by ConnLimiter.
	conn, err := gossh.Dial("tcp", addr, &gossh.ClientConfig{
		User:            "second",
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         3 * time.Second,
	})
	if err != nil {
		t.Fatalf("dial second: %v", err)
	}
	defer conn.Close()

	sess, err := conn.NewSession()
	if err != nil {
		t.Fatalf("new session second: %v", err)
	}
	defer sess.Close()

	if err := sess.RequestPty("dumb", 24, 80, gossh.TerminalModes{}); err != nil {
		t.Fatalf("pty second: %v", err)
	}
	var stderr bytes.Buffer
	sess.Stderr = &stderr
	if err := sess.Shell(); err != nil {
		t.Fatalf("shell second: %v", err)
	}
	if err := sess.Wait(); err == nil {
		t.Fatal("expected second session to exit with error due to per-IP cap")
	}
	if !strings.Contains(stderr.String(), "too many concurrent connections") {
		t.Fatalf("expected rejection message on stderr, got %q", stderr.String())
	}
}

func TestEndToEndGracefulShutdownDrainsSessions(t *testing.T) {
	srv, _, addr := startTestServer(t, nil)

	client := dialInteractiveSSH(t, addr, "drainer")
	client.waitForOutput(t, "Connected as drainer", 3*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("expected clean graceful shutdown with active client, got %v", err)
	}

	if err := client.sess.Wait(); err != nil {
		// Session closing cleanly on hub shutdown may return nil or ExitMissingError.
		var exitMissing *gossh.ExitMissingError
		if !errors.As(err, &exitMissing) {
			t.Fatalf("unexpected session wait error after shutdown: %v", err)
		}
	}
}

func TestRunBindErrorAndServeContextCancel(t *testing.T) {
	// Occupy a local TCP port to confirm Run surfaces bind errors synchronously.
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen occupied: %v", err)
	}
	defer occupied.Close()

	cfg := config.Default()
	cfg.Host = "127.0.0.1"
	cfg.Port = occupied.Addr().(*net.TCPAddr).Port
	cfg.HostKeyPath = filepath.Join(t.TempDir(), "ssh", "run_ed25519")
	cfg.ShutdownTimeout = 2 * time.Second

	room := hub.New(hub.Options{})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	factory := func(p server.SessionParams) tea.Model {
		return tui.New(tui.Params{
			Client:       p.Client,
			Publisher:    room,
			InitialUsers: p.InitialUsers,
			Renderer:     p.Renderer,
			Width:        p.Width,
			Height:       p.Height,
		})
	}

	srv, err := server.New(cfg, room, logger, factory)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Run(context.Background()); err == nil {
		t.Fatal("expected bind error from Run on occupied port")
	}

	// Verify ServeContext exits cleanly when context is canceled with an active SSH client.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen free: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.ServeContext(ctx, ln)
	}()

	client := dialInteractiveSSH(t, ln.Addr().String(), "ctxuser")
	client.waitForOutput(t, "Connected as ctxuser", 3*time.Second)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeContext returned unexpected error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ServeContext to shut down")
	}
}
