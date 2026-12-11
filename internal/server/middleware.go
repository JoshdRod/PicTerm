package server

import (
	"errors"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish"

	"github.com/JoshdRod/PicTerm/internal/hub"
)

type sessionContextKey struct{}

type hubSessionState struct {
	client       *hub.Client
	initialUsers []string
}

func getHubSessionState(sess ssh.Session) (hubSessionState, bool) {
	state, ok := sess.Context().Value(sessionContextKey{}).(hubSessionState)
	return state, ok
}

func trackSessionMiddleware(wg *sync.WaitGroup) wish.Middleware {
	return func(next ssh.Handler) ssh.Handler {
		return func(sess ssh.Session) {
			wg.Add(1)
			defer wg.Done()
			next(sess)
		}
	}
}

func recoverMiddleware(logger *slog.Logger) wish.Middleware {
	return func(next ssh.Handler) ssh.Handler {
		return func(sess ssh.Session) {
			defer func() {
				if r := recover(); r != nil {
					logger.Error(
						"panic in SSH session",
						"panic", r,
						"user", sess.User(),
						"remote", sess.RemoteAddr().String(),
						"stack", string(debug.Stack()),
					)
					wish.Fatalln(sess, "internal server error")
				}
			}()
			next(sess)
		}
	}
}

func loggingMiddleware(logger *slog.Logger) wish.Middleware {
	return func(next ssh.Handler) ssh.Handler {
		return func(sess ssh.Session) {
			start := time.Now()
			pty, _, hasPty := sess.Pty()
			logger.Info(
				"ssh session connected",
				"user", sess.User(),
				"remote", sess.RemoteAddr().String(),
				"pty", hasPty,
				"term", pty.Term,
				"width", pty.Window.Width,
				"height", pty.Window.Height,
			)
			next(sess)
			logger.Info(
				"ssh session disconnected",
				"user", sess.User(),
				"remote", sess.RemoteAddr().String(),
				"duration", time.Since(start).Round(time.Millisecond),
			)
		}
	}
}

func connLimitMiddleware(limiter *ConnLimiter, logger *slog.Logger) wish.Middleware {
	return func(next ssh.Handler) ssh.Handler {
		return func(sess ssh.Session) {
			remote := sess.RemoteAddr().String()
			release, err := limiter.Acquire(remote)
			if err != nil {
				logger.Warn(
					"ssh session rejected by connection limiter",
					"remote", remote,
					"user", sess.User(),
					"reason", err.Error(),
				)
				wish.Fatalln(sess, "Connection rejected:", err.Error())
				return
			}
			defer release()
			next(sess)
		}
	}
}

func hubSessionMiddleware(h *hub.Hub, logger *slog.Logger) wish.Middleware {
	return func(next ssh.Handler) ssh.Handler {
		return func(sess ssh.Session) {
			client, users, err := h.Join(sess.User())
			if err != nil {
				msg := "Unable to join PicTerm right now."
				if errors.Is(err, hub.ErrRoomFull) {
					msg = "PicTerm is currently full. Please try again later."
				} else if errors.Is(err, hub.ErrHubClosed) {
					msg = "PicTerm server is shutting down."
				}
				logger.Warn(
					"ssh session failed to join hub",
					"remote", sess.RemoteAddr().String(),
					"user", sess.User(),
					"error", err,
				)
				wish.Fatalln(sess, msg)
				return
			}
			defer h.Leave(client)

			logger.Debug(
				"client joined hub",
				"client_id", client.ID(),
				"handle", client.Name(),
				"online", len(users),
			)

			sess.Context().SetValue(sessionContextKey{}, hubSessionState{
				client:       client,
				initialUsers: users,
			})
			next(sess)
		}
	}
}
