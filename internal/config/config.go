package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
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
	LogLevel        string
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
		LogLevel:        "info",
	}
}

// Load resolves configuration with precedence: CLI flags > environment variables > defaults.
func Load(args []string, getenv func(string) string) (Config, error) {
	cfg := Default()
	if getenv == nil {
		getenv = func(string) string { return "" }
	}

	if err := applyEnv(&cfg, getenv); err != nil {
		return Config{}, err
	}

	fs := flag.NewFlagSet("picterm", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	fs.StringVar(&cfg.Host, "host", cfg.Host, "Host/IP address to listen on (env: PICTERM_HOST)")
	fs.IntVar(&cfg.Port, "port", cfg.Port, "TCP port to listen on (env: PICTERM_PORT)")
	fs.StringVar(&cfg.HostKeyPath, "host-key", cfg.HostKeyPath, "Path to SSH ed25519 host private key; auto-generated if missing (env: PICTERM_HOST_KEY)")
	fs.IntVar(&cfg.MaxConnections, "max-conns", cfg.MaxConnections, "Maximum total concurrent SSH sessions (env: PICTERM_MAX_CONNS)")
	fs.IntVar(&cfg.MaxConnsPerIP, "max-conns-per-ip", cfg.MaxConnsPerIP, "Maximum concurrent SSH sessions per IP (env: PICTERM_MAX_CONNS_PER_IP)")
	fs.DurationVar(&cfg.IdleTimeout, "idle-timeout", cfg.IdleTimeout, "Disconnect idle SSH sessions after this duration; 0 disables (env: PICTERM_IDLE_TIMEOUT)")
	fs.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", cfg.ShutdownTimeout, "Graceful shutdown timeout (env: PICTERM_SHUTDOWN_TIMEOUT)")
	fs.Float64Var(&cfg.RateLimitPerSec, "rate-limit", cfg.RateLimitPerSec, "Sustained messages per second per user; 0 disables (env: PICTERM_RATE_LIMIT)")
	fs.IntVar(&cfg.RateLimitBurst, "rate-burst", cfg.RateLimitBurst, "Burst messages allowed per user (env: PICTERM_RATE_BURST)")
	fs.IntVar(&cfg.MaxTextLength, "max-text-len", cfg.MaxTextLength, "Maximum runes per text message (env: PICTERM_MAX_TEXT_LEN)")
	fs.IntVar(&cfg.MaxCanvasWidth, "max-canvas-width", cfg.MaxCanvasWidth, "Maximum canvas width (env: PICTERM_MAX_CANVAS_WIDTH)")
	fs.IntVar(&cfg.MaxCanvasHeight, "max-canvas-height", cfg.MaxCanvasHeight, "Maximum canvas height (env: PICTERM_MAX_CANVAS_HEIGHT)")
	fs.IntVar(&cfg.MaxCanvasBytes, "max-canvas-bytes", cfg.MaxCanvasBytes, "Maximum canvas payload size in bytes (env: PICTERM_MAX_CANVAS_BYTES)")
	fs.IntVar(&cfg.ClientQueueSize, "client-queue-size", cfg.ClientQueueSize, "Buffered outbound event queue size per client (env: PICTERM_CLIENT_QUEUE_SIZE)")
	fs.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Log level: debug, info, warn, error (env: PICTERM_LOG_LEVEL)")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// UsageText returns formatted CLI flag usage help.
func UsageText() string {
	cfg := Default()
	var b strings.Builder
	fs := flag.NewFlagSet("picterm", flag.ContinueOnError)
	fs.SetOutput(&b)

	fs.StringVar(&cfg.Host, "host", cfg.Host, "Host/IP address to listen on (env: PICTERM_HOST)")
	fs.IntVar(&cfg.Port, "port", cfg.Port, "TCP port to listen on (env: PICTERM_PORT)")
	fs.StringVar(&cfg.HostKeyPath, "host-key", cfg.HostKeyPath, "Path to SSH ed25519 host private key; auto-generated if missing (env: PICTERM_HOST_KEY)")
	fs.IntVar(&cfg.MaxConnections, "max-conns", cfg.MaxConnections, "Maximum total concurrent SSH sessions (env: PICTERM_MAX_CONNS)")
	fs.IntVar(&cfg.MaxConnsPerIP, "max-conns-per-ip", cfg.MaxConnsPerIP, "Maximum concurrent SSH sessions per IP (env: PICTERM_MAX_CONNS_PER_IP)")
	fs.DurationVar(&cfg.IdleTimeout, "idle-timeout", cfg.IdleTimeout, "Disconnect idle SSH sessions after this duration; 0 disables (env: PICTERM_IDLE_TIMEOUT)")
	fs.DurationVar(&cfg.ShutdownTimeout, "shutdown-timeout", cfg.ShutdownTimeout, "Graceful shutdown timeout (env: PICTERM_SHUTDOWN_TIMEOUT)")
	fs.Float64Var(&cfg.RateLimitPerSec, "rate-limit", cfg.RateLimitPerSec, "Sustained messages per second per user; 0 disables (env: PICTERM_RATE_LIMIT)")
	fs.IntVar(&cfg.RateLimitBurst, "rate-burst", cfg.RateLimitBurst, "Burst messages allowed per user (env: PICTERM_RATE_BURST)")
	fs.IntVar(&cfg.MaxTextLength, "max-text-len", cfg.MaxTextLength, "Maximum runes per text message (env: PICTERM_MAX_TEXT_LEN)")
	fs.IntVar(&cfg.MaxCanvasWidth, "max-canvas-width", cfg.MaxCanvasWidth, "Maximum canvas width (env: PICTERM_MAX_CANVAS_WIDTH)")
	fs.IntVar(&cfg.MaxCanvasHeight, "max-canvas-height", cfg.MaxCanvasHeight, "Maximum canvas height (env: PICTERM_MAX_CANVAS_HEIGHT)")
	fs.IntVar(&cfg.MaxCanvasBytes, "max-canvas-bytes", cfg.MaxCanvasBytes, "Maximum canvas payload size in bytes (env: PICTERM_MAX_CANVAS_BYTES)")
	fs.IntVar(&cfg.ClientQueueSize, "client-queue-size", cfg.ClientQueueSize, "Buffered outbound event queue size per client (env: PICTERM_CLIENT_QUEUE_SIZE)")
	fs.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Log level: debug, info, warn, error (env: PICTERM_LOG_LEVEL)")

	fs.PrintDefaults()
	return b.String()
}

func applyEnv(cfg *Config, getenv func(string) string) error {
	if v := strings.TrimSpace(getenv("PICTERM_HOST")); v != "" {
		cfg.Host = v
	}
	if err := envInt("PICTERM_PORT", getenv, &cfg.Port); err != nil {
		return err
	}
	if v := strings.TrimSpace(getenv("PICTERM_HOST_KEY")); v != "" {
		cfg.HostKeyPath = v
	}
	if err := envInt("PICTERM_MAX_CONNS", getenv, &cfg.MaxConnections); err != nil {
		return err
	}
	if err := envInt("PICTERM_MAX_CONNS_PER_IP", getenv, &cfg.MaxConnsPerIP); err != nil {
		return err
	}
	if err := envDuration("PICTERM_IDLE_TIMEOUT", getenv, &cfg.IdleTimeout); err != nil {
		return err
	}
	if err := envDuration("PICTERM_SHUTDOWN_TIMEOUT", getenv, &cfg.ShutdownTimeout); err != nil {
		return err
	}
	if err := envFloat("PICTERM_RATE_LIMIT", getenv, &cfg.RateLimitPerSec); err != nil {
		return err
	}
	if err := envInt("PICTERM_RATE_BURST", getenv, &cfg.RateLimitBurst); err != nil {
		return err
	}
	if err := envInt("PICTERM_MAX_TEXT_LEN", getenv, &cfg.MaxTextLength); err != nil {
		return err
	}
	if err := envInt("PICTERM_MAX_CANVAS_WIDTH", getenv, &cfg.MaxCanvasWidth); err != nil {
		return err
	}
	if err := envInt("PICTERM_MAX_CANVAS_HEIGHT", getenv, &cfg.MaxCanvasHeight); err != nil {
		return err
	}
	if err := envInt("PICTERM_MAX_CANVAS_BYTES", getenv, &cfg.MaxCanvasBytes); err != nil {
		return err
	}
	if err := envInt("PICTERM_CLIENT_QUEUE_SIZE", getenv, &cfg.ClientQueueSize); err != nil {
		return err
	}
	if v := strings.TrimSpace(getenv("PICTERM_LOG_LEVEL")); v != "" {
		cfg.LogLevel = v
	}
	return nil
}

func envInt(key string, getenv func(string) string, dst *int) error {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return nil
	}
	val, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("invalid %s=%q: %w", key, raw, err)
	}
	*dst = val
	return nil
}

func envFloat(key string, getenv func(string) string, dst *float64) error {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return nil
	}
	val, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return fmt.Errorf("invalid %s=%q: %w", key, raw, err)
	}
	*dst = val
	return nil
}

func envDuration(key string, getenv func(string) string, dst *time.Duration) error {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return nil
	}
	val, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid %s=%q: %w", key, raw, err)
	}
	*dst = val
	return nil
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
	if c.RateLimitPerSec < 0 {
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
	if _, err := c.ParseLogLevel(); err != nil {
		return err
	}
	return nil
}

// Addr returns the host:port listen address.
func (c Config) Addr() string {
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// ParseLogLevel converts LogLevel string into slog.Level.
func (c Config) ParseLogLevel() (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(c.LogLevel)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info", "":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("invalid log-level %q (want debug, info, warn, or error)", c.LogLevel)
	}
}
