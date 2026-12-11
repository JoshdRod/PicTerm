package config

import (
	"math"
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

	cfg.Host = "::1"
	cfg.Port = 3333
	if cfg.Addr() != "[::1]:3333" {
		t.Fatalf("expected IPv6 addr [::1]:3333, got %q", cfg.Addr())
	}
}

func TestValidateErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"port too high", func(c *Config) { c.Port = 70000 }},
		{"negative port", func(c *Config) { c.Port = -1 }},
		{"empty host key", func(c *Config) { c.HostKeyPath = "   " }},
		{"zero max conns", func(c *Config) { c.MaxConnections = 0 }},
		{"zero max conns per ip", func(c *Config) { c.MaxConnsPerIP = 0 }},
		{"negative idle timeout", func(c *Config) { c.IdleTimeout = -time.Second }},
		{"zero shutdown timeout", func(c *Config) { c.ShutdownTimeout = 0 }},
		{"negative rate limit", func(c *Config) { c.RateLimitPerSec = -1 }},
		{"NaN rate limit", func(c *Config) { c.RateLimitPerSec = math.NaN() }},
		{"zero burst with positive rate", func(c *Config) { c.RateLimitPerSec = 1; c.RateLimitBurst = 0 }},
		{"zero max text len", func(c *Config) { c.MaxTextLength = 0 }},
		{"zero canvas width", func(c *Config) { c.MaxCanvasWidth = 0 }},
		{"zero canvas height", func(c *Config) { c.MaxCanvasHeight = 0 }},
		{"zero canvas bytes", func(c *Config) { c.MaxCanvasBytes = 0 }},
		{"zero client queue size", func(c *Config) { c.ClientQueueSize = 0 }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected validation error for %q, got nil", tc.name)
			}
		})
	}
}
