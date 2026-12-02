// Package config loads and validates process configuration from the
// environment. Validation happens once at startup and reports every problem
// together so that an operator can fix them in a single pass.
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// Supported deployment environments.
const (
	EnvDev        = "dev"
	EnvTest       = "test"
	EnvStaging    = "staging"
	EnvProduction = "production"
)

// Config holds process-level settings shared by every binary.
type Config struct {
	Env               string
	ServiceName       string
	LogLevel          string
	LogFormat         string
	HTTPAddr          string
	ShutdownTimeout   time.Duration
	ReadHeaderTimeout time.Duration
}

// Load reads configuration using getenv (os.Getenv when nil), applies
// defaults and validates the result. All validation problems are reported
// together in a single apperr.KindInvalid error with code "config_invalid".
func Load(getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}

	var errs []error
	cfg := Config{
		Env:         strings.ToLower(text(getenv, "TGS_ENV", EnvDev)),
		ServiceName: text(getenv, "TGS_SERVICE_NAME", "tgs"),
		LogLevel:    strings.ToLower(text(getenv, "TGS_LOG_LEVEL", "info")),
		LogFormat:   strings.ToLower(text(getenv, "TGS_LOG_FORMAT", "json")),
		HTTPAddr:    text(getenv, "TGS_HTTP_ADDR", ":8080"),
	}

	var err error
	cfg.ShutdownTimeout, err = duration(getenv, "TGS_SHUTDOWN_TIMEOUT", 30*time.Second)
	if err != nil {
		errs = append(errs, err)
	}
	cfg.ReadHeaderTimeout, err = duration(getenv, "TGS_READ_HEADER_TIMEOUT", 10*time.Second)
	if err != nil {
		errs = append(errs, err)
	}

	errs = append(errs, cfg.validate()...)
	if len(errs) > 0 {
		return Config{}, apperr.Wrap(apperr.KindInvalid, "config_invalid", "invalid configuration", errors.Join(errs...))
	}
	return cfg, nil
}

func (c Config) validate() []error {
	var errs []error

	switch c.Env {
	case EnvDev, EnvTest, EnvStaging, EnvProduction:
	default:
		errs = append(errs, fmt.Errorf("TGS_ENV: %q must be one of dev, test, staging, production", c.Env))
	}

	if c.ServiceName == "" || len(c.ServiceName) > 64 || strings.ContainsAny(c.ServiceName, " \t\r\n") {
		errs = append(errs, fmt.Errorf("TGS_SERVICE_NAME: %q must be 1-64 characters without whitespace", c.ServiceName))
	}

	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("TGS_LOG_LEVEL: %q must be one of debug, info, warn, error", c.LogLevel))
	}

	switch c.LogFormat {
	case "json", "text":
	default:
		errs = append(errs, fmt.Errorf("TGS_LOG_FORMAT: %q must be json or text", c.LogFormat))
	}

	if !validHTTPAddr(c.HTTPAddr) {
		errs = append(errs, fmt.Errorf("TGS_HTTP_ADDR: %q must be host:port with a port from 1 to 65535", c.HTTPAddr))
	}

	if c.ShutdownTimeout <= 0 || c.ShutdownTimeout > 5*time.Minute {
		errs = append(errs, fmt.Errorf("TGS_SHUTDOWN_TIMEOUT: %s must be greater than 0 and at most 5m", c.ShutdownTimeout))
	}

	if c.ReadHeaderTimeout <= 0 || c.ReadHeaderTimeout > time.Minute {
		errs = append(errs, fmt.Errorf("TGS_READ_HEADER_TIMEOUT: %s must be greater than 0 and at most 1m", c.ReadHeaderTimeout))
	}

	return errs
}

func validHTTPAddr(addr string) bool {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return false
	}
	return n >= 1 && n <= 65535
}

func text(getenv func(string) string, key, def string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return def
}

func duration(getenv func(string) string, key string, def time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return def, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return def, fmt.Errorf("%s: %q is not a valid duration", key, raw)
	}
	return d, nil
}
