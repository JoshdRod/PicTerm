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

func startTestServer(t *testing.T, modify func(*config.Config)) (*server.Server, *hub.Hub, string, context.CancelFunc) {
	t.Helper()

	cfg := config.Default()
	cfg.Host = "127.0.0.1"
	cfg.Port = 0
	cfg.HostKeyPath = filepath.Join(t.TempDir(), "ssh", "test_ed25519")
	cfg.ShutdownTimeout = 2 * time.Second
	if modify != nil {
		modify(&cfg)
	}

	room := hub.New(cfg, nil)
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

	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ctx, ln)
	}()

	t.Cleanup(func() {
		cancel()
		if err := <-serveErr; err != nil {
			t.Errorf("Serve returned error: %v", err)
		}
	})

	return srv, room, ln.Addr().String(), cancel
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
	_, room, addr, _ := startTestServer(t, nil)

	alice := dialInteractiveSSH(t, addr, "alice")
	alice.waitForOutput(t, "Connected as alice", 3*time.Second)

	alice2 := dialInteractiveSSH(t, addr, "alice")
	alice2.waitForOutput(t, "Connected as alice-2", 3*time.Second)
	alice.waitForOutput(t, "* alice-2 joined", 3*time.Second)

	if _, err := io.WriteString(alice.stdin, "hello picterm\r"); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	alice.waitForOutput(t, "hello picterm", 3*time.Second)
	alice2.waitForOutput(t, "hello picterm", 3*time.Second)

	if _, err := alice.stdin.Write([]byte{0x03}); err != nil {
		t.Fatalf("write ctrl+c: %v", err)
	}
	alice2.waitForOutput(t, "* alice left", 3*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(room.Users()) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := len(room.Users()); got != 1 {
		t.Fatalf("expected 1 connected client after alice quit, got %d", got)
	}
}

func TestEndToEndRejectsNonPTYSession(t *testing.T) {
	_, room, addr, _ := startTestServer(t, nil)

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
	if err := sess.Run("ls"); err == nil {
		t.Fatal("expected non-PTY exec session to fail")
	}
	if len(room.Users()) != 0 {
		t.Fatalf("non-PTY client should never join hub, got %v", room.Users())
	}
}

func TestEndToEndPerIPAndGlobalConnectionLimits(t *testing.T) {
	_, _, addr, _ := startTestServer(t, func(cfg *config.Config) {
		cfg.MaxConnsPerIP = 1
	})

	first := dialInteractiveSSH(t, addr, "first")
	first.waitForOutput(t, "Connected as first", 3*time.Second)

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
	_, _, addr, cancel := startTestServer(t, nil)

	client := dialInteractiveSSH(t, addr, "drainer")
	client.waitForOutput(t, "Connected as drainer", 3*time.Second)

	cancel()

	if err := client.sess.Wait(); err != nil {
		var exitMissing *gossh.ExitMissingError
		if !errors.As(err, &exitMissing) {
			t.Fatalf("unexpected session wait error after shutdown: %v", err)
		}
	}
}

func TestRunReturnsBindErrorSynchronously(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen occupied: %v", err)
	}
	defer occupied.Close()

	cfg := config.Default()
	cfg.Host = "127.0.0.1"
	cfg.Port = occupied.Addr().(*net.TCPAddr).Port
	cfg.HostKeyPath = filepath.Join(t.TempDir(), "ssh", "run_ed25519")

	room := hub.New(cfg, nil)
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

	srv, err := server.New(cfg, room, slog.New(slog.NewTextHandler(io.Discard, nil)), factory)
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Run(context.Background()); err == nil {
		t.Fatal("expected bind error from Run on occupied port")
	}
}
