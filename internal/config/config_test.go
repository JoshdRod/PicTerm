package config

import (
	"errors"
	"flag"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestDefaultValidates(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Default().Validate() unexpected error: %v", err)
	}
	if cfg.Addr() != "0.0.0.0:2222" {
		t.Fatalf("expected default addr 0.0.0.0:2222, got %q", cfg.Addr())
	}
}

func TestLoadPrecedenceFlagsOverEnvOverDefaults(t *testing.T) {
	env := map[string]string{
		"PICTERM_HOST":              "127.0.0.1",
		"PICTERM_PORT":              "2200",
		"PICTERM_HOST_KEY":          "/tmp/env_key",
		"PICTERM_MAX_CONNS":         "50",
		"PICTERM_MAX_CONNS_PER_IP":  "4",
		"PICTERM_IDLE_TIMEOUT":      "10m",
		"PICTERM_SHUTDOWN_TIMEOUT":  "3s",
		"PICTERM_RATE_LIMIT":        "5.5",
		"PICTERM_RATE_BURST":        "10",
		"PICTERM_MAX_TEXT_LEN":      "250",
		"PICTERM_MAX_CANVAS_WIDTH":  "64",
		"PICTERM_MAX_CANVAS_HEIGHT": "32",
		"PICTERM_MAX_CANVAS_BYTES":  "4096",
		"PICTERM_CLIENT_QUEUE_SIZE": "16",
		"PICTERM_LOG_LEVEL":         "debug",
	}
	getenv := func(k string) string { return env[k] }

	// Env overrides defaults.
	cfg, err := Load(nil, getenv)
	if err != nil {
		t.Fatalf("Load(env) unexpected error: %v", err)
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 2200 || cfg.MaxConnections != 50 || cfg.IdleTimeout != 10*time.Minute {
		t.Fatalf("env values not applied: %+v", cfg)
	}
	lvl, err := cfg.ParseLogLevel()
	if err != nil || lvl != slog.LevelDebug {
		t.Fatalf("expected debug log level, got %v (err=%v)", lvl, err)
	}

	// CLI flags override env.
	cfg, err = Load([]string{"--port", "3333", "--host", "::1", "--log-level", "warn"}, getenv)
	if err != nil {
		t.Fatalf("Load(flags+env) unexpected error: %v", err)
	}
	if cfg.Port != 3333 || cfg.Host != "::1" || cfg.LogLevel != "warn" {
		t.Fatalf("CLI flags did not override env: %+v", cfg)
	}
	if cfg.Addr() != "[::1]:3333" {
		t.Fatalf("expected IPv6 addr [::1]:3333, got %q", cfg.Addr())
	}
	// Non-overridden env value remains intact.
	if cfg.MaxConnections != 50 {
		t.Fatalf("expected env MaxConnections=50 to persist, got %d", cfg.MaxConnections)
	}
}

func TestLoadValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{name: "invalid port flag", args: []string{"--port", "70000"}},
		{name: "invalid env int", env: map[string]string{"PICTERM_PORT": "notanint"}},
		{name: "invalid env duration", env: map[string]string{"PICTERM_IDLE_TIMEOUT": "forever"}},
		{name: "zero max conns", args: []string{"--max-conns", "0"}},
		{name: "negative rate limit", args: []string{"--rate-limit", "-1"}},
		{name: "zero burst with positive rate", args: []string{"--rate-limit", "1", "--rate-burst", "0"}},
		{name: "invalid log level", args: []string{"--log-level", "verbose"}},
		{name: "unexpected positional arg", args: []string{"extra"}},
		{name: "empty host key", args: []string{"--host-key", "   "}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			if _, err := Load(tc.args, getenv); err == nil {
				t.Fatalf("expected error for case %q, got nil", tc.name)
			}
		})
	}
}

func TestHelpFlagAndUsage(t *testing.T) {
	_, err := Load([]string{"--help"}, nil)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp, got %v", err)
	}
	usage := UsageText()
	for _, want := range []string{"-port", "-host-key", "-max-conns", "PICTERM_PORT"} {
		if !strings.Contains(usage, want) {
			t.Errorf("UsageText missing %q", want)
		}
	}
}
