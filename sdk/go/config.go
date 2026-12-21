// Copyright (c) 2026 Tencent Inc.
// SPDX-License-Identifier: Apache-2.0

package cubesandbox

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultAPIURL         = "http://127.0.0.1:3000"
	defaultProxyPortHTTP  = 80
	defaultSandboxDomain  = "cube.app"
	defaultSandboxTimeout = 300 * time.Second
	defaultRequestTimeout = 30 * time.Second
)

// Config holds SDK configuration for control-plane and data-plane requests.
type Config struct {
	APIURL     string
	APIKey     string
	TemplateID string
	// MCPTemplateID is the template ID or alias tried first when
	// CreateOptions.MCP is set without a TemplateID; TemplateID is the fallback
	// if it does not exist. Defaults to DefaultMCPTemplateID.
	MCPTemplateID  string
	ProxyNodeIP    string
	ProxyPortHTTP  int
	ProxyScheme    string
	SandboxDomain  string
	Timeout        time.Duration
	RequestTimeout time.Duration
	// TracesEnabled makes control- and data-plane requests carry a W3C
	// traceparent header so server-side spans join one trace per operation.
	// The SDK itself does not export spans. Env: CUBE_TRACES_ENABLED.
	TracesEnabled bool
	// TracesSampleRatio is the client-side root sampling ratio in [0, 1];
	// out-of-range values normalize to 1.0. Env: OTEL_TRACES_SAMPLER with
	// OTEL_TRACES_SAMPLER_ARG, mirroring the server-side fallbacks in
	// docs/guide/tracing.md.
	TracesSampleRatio float64
	// WrapTransport optionally wraps the RoundTripper of both the control-
	// and data-plane clients the SDK builds, e.g. otelhttp.NewTransport to
	// attach the application's own OpenTelemetry instrumentation. The SDK
	// keeps its dial and timeout behavior; only the transport is wrapped.
	WrapTransport func(http.RoundTripper) http.RoundTripper
}

// NewConfigFromEnv builds Config from environment variables.
//
// CUBE_API_URL and CUBE_API_KEY take precedence over E2B_API_URL and
// E2B_API_KEY for compatibility with existing E2B-style deployments.
func NewConfigFromEnv() Config {
	cfg := Config{
		APIURL:         firstEnv("CUBE_API_URL", "E2B_API_URL"),
		APIKey:         firstEnv("CUBE_API_KEY", "E2B_API_KEY"),
		TemplateID:     strings.TrimSpace(os.Getenv("CUBE_TEMPLATE_ID")),
		MCPTemplateID:  strings.TrimSpace(os.Getenv("CUBE_MCP_TEMPLATE_ID")),
		ProxyNodeIP:    strings.TrimSpace(os.Getenv("CUBE_PROXY_NODE_IP")),
		ProxyPortHTTP:  parseIntEnv("CUBE_PROXY_PORT_HTTP", defaultProxyPortHTTP),
		ProxyScheme:    strings.TrimSpace(os.Getenv("CUBE_PROXY_SCHEME")),
		SandboxDomain:  strings.TrimSpace(os.Getenv("CUBE_SANDBOX_DOMAIN")),
		Timeout:        parseDurationEnv("CUBE_TIMEOUT", defaultSandboxTimeout),
		RequestTimeout: parseDurationEnv("CUBE_REQUEST_TIMEOUT", defaultRequestTimeout),
	}
	cfg.TracesEnabled, cfg.TracesSampleRatio = traceEnvConfig()
	return normalizeConfig(cfg)
}

func normalizeConfig(cfg Config) Config {
	cfg.APIURL = strings.TrimRight(strings.TrimSpace(cfg.APIURL), "/")
	if cfg.APIURL == "" {
		cfg.APIURL = defaultAPIURL
	}
	cfg.MCPTemplateID = strings.TrimSpace(cfg.MCPTemplateID)
	if cfg.MCPTemplateID == "" {
		cfg.MCPTemplateID = DefaultMCPTemplateID
	}
	cfg.SandboxDomain = strings.TrimSpace(cfg.SandboxDomain)
	if cfg.SandboxDomain == "" {
		cfg.SandboxDomain = defaultSandboxDomain
	}
	if cfg.ProxyPortHTTP <= 0 {
		cfg.ProxyPortHTTP = defaultProxyPortHTTP
	}
	cfg.ProxyScheme = normalizeProxyScheme(cfg.ProxyScheme, cfg.ProxyPortHTTP)
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultSandboxTimeout
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = defaultRequestTimeout
	}
	if cfg.TracesSampleRatio < 0 || cfg.TracesSampleRatio > 1 {
		cfg.TracesSampleRatio = 1.0
	}
	return cfg
}

func normalizeProxyScheme(scheme string, port int) string {
	normalized := strings.ToLower(strings.TrimSpace(scheme))
	switch normalized {
	case "http", "https":
		return normalized
	}
	if port == 443 {
		return "https"
	}
	return "http"
}

func firstEnv(names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	return ""
}

func parseIntEnv(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func parseDurationEnv(name string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	if parsed, err := time.ParseDuration(value); err == nil && parsed > 0 {
		return parsed
	}
	seconds, err := strconv.ParseFloat(value, 64)
	if err != nil || seconds <= 0 {
		return fallback
	}
	return time.Duration(seconds * float64(time.Second))
}

func parseBoolEnv(name string) bool {
	parsed, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(name)))
	return err == nil && parsed
}

// traceEnvConfig resolves CUBE_TRACES_ENABLED together with the standard
// OTEL sampler variables, applying the same fallbacks as the server side:
// unknown samplers keep the default, invalid ratios fall back to 1.0, and
// always_off keeps propagation with the sampled flag cleared.
func traceEnvConfig() (enabled bool, ratio float64) {
	enabled = parseBoolEnv("CUBE_TRACES_ENABLED")
	ratio = 1.0
	if !enabled {
		return false, ratio
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("OTEL_TRACES_SAMPLER"))) {
	case "always_off", "parentbased_always_off":
		return true, 0
	case "traceidratio", "parentbased_traceidratio":
		arg := strings.TrimSpace(os.Getenv("OTEL_TRACES_SAMPLER_ARG"))
		if arg == "" {
			return true, ratio
		}
		parsed, err := strconv.ParseFloat(arg, 64)
		if err != nil || parsed < 0 || parsed > 1 {
			return true, ratio
		}
		return true, parsed
	}
	return true, ratio
}

func durationSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	seconds := int(d / time.Second)
	if d%time.Second != 0 {
		seconds++
	}
	return seconds
}

// timeoutPayloadSeconds maps a duration to wire seconds. See docs/guide/lifecycle.md.
func timeoutPayloadSeconds(d time.Duration) int {
	if d < 0 {
		return -1
	}
	return durationSeconds(d)
}
