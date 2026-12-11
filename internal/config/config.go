package config

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime settings for the PicTerm SSH server and in-memory hub.
type Config struct {
	Host            string
	Port            int
	HostKeyPath     string
	MaxConnections  int
	MaxConnsPerIP   int
	IdleTimeout     time.Duration
	ShutdownTimeout time.Duration
	RateLimitPerSec float64
	RateLimitBurst  int
	MaxTextLength   int
	MaxCanvasWidth  int
	MaxCanvasHeight int
	MaxCanvasBytes  int
	ClientQueueSize int
	LogLevel        slog.Level
}

// Default returns sensible server defaults suitable for local dev and small deployments.
func Default() Config {
	return Config{
		Host:            "0.0.0.0",
		Port:            2222,
		HostKeyPath:     ".ssh/picterm_ed25519",
		MaxConnections:  128,
		MaxConnsPerIP:   8,
		IdleTimeout:     15 * time.Minute,
		ShutdownTimeout: 5 * time.Second,
		RateLimitPerSec: 2.0,
		RateLimitBurst:  5,
		MaxTextLength:   500,
		MaxCanvasWidth:  128,
		MaxCanvasHeight: 64,
		MaxCanvasBytes:  16 * 1024,
		ClientQueueSize: 64,
		LogLevel:        slog.LevelInfo,
	}
}

// Validate checks that all config fields are within valid bounds.
func (c Config) Validate() error {
	if c.Port < 0 || c.Port > 65535 {
		return fmt.Errorf("port must be between 0 and 65535, got %d", c.Port)
	}
	if strings.TrimSpace(c.HostKeyPath) == "" {
		return errors.New("host-key path cannot be empty")
	}
	if c.MaxConnections < 1 {
		return fmt.Errorf("max-conns must be >= 1, got %d", c.MaxConnections)
	}
	if c.MaxConnsPerIP < 1 {
		return fmt.Errorf("max-conns-per-ip must be >= 1, got %d", c.MaxConnsPerIP)
	}
	if c.IdleTimeout < 0 {
		return fmt.Errorf("idle-timeout must be >= 0, got %s", c.IdleTimeout)
	}
	if c.ShutdownTimeout <= 0 {
		return fmt.Errorf("shutdown-timeout must be > 0, got %s", c.ShutdownTimeout)
	}
	if math.IsNaN(c.RateLimitPerSec) || math.IsInf(c.RateLimitPerSec, 0) || c.RateLimitPerSec < 0 {
		return fmt.Errorf("rate-limit must be >= 0, got %v", c.RateLimitPerSec)
	}
	if c.RateLimitPerSec > 0 && c.RateLimitBurst < 1 {
		return fmt.Errorf("rate-burst must be >= 1 when rate-limit is enabled, got %d", c.RateLimitBurst)
	}
	if c.MaxTextLength < 1 {
		return fmt.Errorf("max-text-len must be >= 1, got %d", c.MaxTextLength)
	}
	if c.MaxCanvasWidth < 1 || c.MaxCanvasHeight < 1 || c.MaxCanvasBytes < 1 {
		return errors.New("canvas limits (width, height, bytes) must be >= 1")
	}
	if c.ClientQueueSize < 1 {
		return fmt.Errorf("client-queue-size must be >= 1, got %d", c.ClientQueueSize)
	}
	return nil
}

// Addr returns the host:port listen address.
func (c Config) Addr() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}
