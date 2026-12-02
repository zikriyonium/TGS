package config

import (
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func env(pairs ...string) func(string) string {
	m := make(map[string]string, len(pairs))
	for _, p := range pairs {
		k, v, _ := strings.Cut(p, "=")
		m[k] = v
	}
	return func(key string) string { return m[key] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env())
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Env != EnvDev || cfg.ServiceName != "tgs" || cfg.LogLevel != "info" ||
		cfg.LogFormat != "json" || cfg.HTTPAddr != ":8080" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.ShutdownTimeout != 30*time.Second || cfg.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("unexpected default timeouts: %+v", cfg)
	}
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := Load(env(
		"TGS_ENV=Production",
		"TGS_SERVICE_NAME=tgs-api",
		"TGS_LOG_LEVEL=DEBUG",
		"TGS_LOG_FORMAT=text",
		"TGS_HTTP_ADDR=127.0.0.1:9090",
		"TGS_SHUTDOWN_TIMEOUT=45s",
		"TGS_READ_HEADER_TIMEOUT=5s",
	))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Env != EnvProduction || cfg.ServiceName != "tgs-api" || cfg.LogLevel != "debug" ||
		cfg.LogFormat != "text" || cfg.HTTPAddr != "127.0.0.1:9090" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.ShutdownTimeout != 45*time.Second || cfg.ReadHeaderTimeout != 5*time.Second {
		t.Fatalf("unexpected timeouts: %+v", cfg)
	}
}

func TestLoadReportsAllProblemsTogether(t *testing.T) {
	_, err := Load(env(
		"TGS_ENV=prod",
		"TGS_LOG_LEVEL=loud",
		"TGS_LOG_FORMAT=xml",
		"TGS_HTTP_ADDR=nope",
		"TGS_SHUTDOWN_TIMEOUT=-1s",
		"TGS_READ_HEADER_TIMEOUT=abc",
	))
	if err == nil {
		t.Fatal("Load() expected an error")
	}
	if apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("kind = %v, want invalid", apperr.KindOf(err))
	}
	if apperr.CodeOf(err) != "config_invalid" {
		t.Fatalf("code = %q, want config_invalid", apperr.CodeOf(err))
	}
	for _, key := range []string{
		"TGS_ENV", "TGS_LOG_LEVEL", "TGS_LOG_FORMAT",
		"TGS_HTTP_ADDR", "TGS_SHUTDOWN_TIMEOUT", "TGS_READ_HEADER_TIMEOUT",
	} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error does not mention %s: %v", key, err)
		}
	}
}

func TestValidHTTPAddr(t *testing.T) {
	tests := []struct {
		addr string
		ok   bool
	}{
		{":8080", true},
		{"0.0.0.0:80", true},
		{"127.0.0.1:65535", true},
		{"host:0", false},
		{"host:70000", false},
		{"8080", false},
		{"", false},
		{"host:abc", false},
	}
	for _, tt := range tests {
		if got := validHTTPAddr(tt.addr); got != tt.ok {
			t.Errorf("validHTTPAddr(%q) = %v, want %v", tt.addr, got, tt.ok)
		}
	}
}
