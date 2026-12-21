// Copyright (c) 2026 Tencent Inc.
// SPDX-License-Identifier: Apache-2.0

package cubesandbox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var traceparentPattern = regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-0[01]$`)

func tracedConfig(apiURL string) Config {
	return Config{
		APIURL:            apiURL,
		Timeout:           300 * time.Second,
		RequestTimeout:    time.Second,
		TracesEnabled:     true,
		TracesSampleRatio: 1,
	}
}

func TestRequestsOmitTraceparentByDefault(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Traceparent")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, sandboxJSON(testSandboxID, "tpl-env"))
	}))
	defer server.Close()

	client := NewClient(Config{APIURL: server.URL, Timeout: 300 * time.Second, RequestTimeout: time.Second})
	if _, err := client.Create(context.Background(), CreateOptions{TemplateID: "tpl-env"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got != "" {
		t.Fatalf("Traceparent=%q, want none when tracing is disabled", got)
	}
}

func TestCreateSendsTraceparentWhenEnabled(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Traceparent")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, sandboxJSON(testSandboxID, "tpl-env"))
	}))
	defer server.Close()

	client := NewClient(tracedConfig(server.URL))
	if _, err := client.Create(context.Background(), CreateOptions{TemplateID: "tpl-env"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !traceparentPattern.MatchString(got) {
		t.Fatalf("Traceparent=%q does not match the W3C format", got)
	}
	if !strings.HasSuffix(got, "-01") {
		t.Fatalf("ratio 1.0 must set the sampled flag: %q", got)
	}
}

func TestCloneSharesOneTrace(t *testing.T) {
	var mu sync.Mutex
	var headers []string
	var created atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get("Traceparent"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/snapshots"):
			fmt.Fprint(w, `{"snapshotID":"snap-trace"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/sandboxes":
			id := created.Add(1)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, sandboxJSON(fmt.Sprintf("tr-%d", id), "snap-trace"))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := NewClient(tracedConfig(server.URL))
	source := &Sandbox{client: client, SandboxID: testSandboxID}
	if _, err := source.Clone(context.Background(), CloneOptions{N: 3, Concurrency: 2}); err != nil {
		t.Fatalf("Clone: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(headers) != 4 { // 1 snapshot + 3 creates
		t.Fatalf("captured %d requests, want 4: %v", len(headers), headers)
	}
	traceID := ""
	spanIDs := map[string]bool{}
	for _, h := range headers {
		if !traceparentPattern.MatchString(h) {
			t.Fatalf("Traceparent=%q does not match the W3C format", h)
		}
		parts := strings.Split(h, "-")
		if traceID == "" {
			traceID = parts[1]
		} else if parts[1] != traceID {
			t.Fatalf("clone requests span multiple traces: %v", headers)
		}
		if spanIDs[parts[2]] {
			t.Fatalf("duplicate span ID %q across requests: %v", parts[2], headers)
		}
		spanIDs[parts[2]] = true
	}
}

func TestEnvdRequestCarriesTraceparent(t *testing.T) {
	client := NewClient(tracedConfig(""))
	sb := &Sandbox{client: client, SandboxID: "sb-1", Domain: "cube.app"}
	req, err := sb.newEnvdRequest(context.Background(), http.MethodGet, "/files", url.Values{}, nil)
	if err != nil {
		t.Fatalf("newEnvdRequest: %v", err)
	}
	if !traceparentPattern.MatchString(req.Header.Get("Traceparent")) {
		t.Fatalf("Traceparent=%q does not match the W3C format", req.Header.Get("Traceparent"))
	}
}

func TestSetTraceparentKeepsCallerHeader(t *testing.T) {
	const preset = "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01"
	req := httptest.NewRequest(http.MethodGet, "http://cube.app/x", nil)
	req.Header.Set("Traceparent", preset)
	setTraceparent(context.Background(), req, normalizeConfig(tracedConfig("")))
	if got := req.Header.Get("Traceparent"); got != preset {
		t.Fatalf("existing traceparent overwritten: %q", got)
	}
}

func TestWithClientTraceSeedsOnceAndDisabledIsNoop(t *testing.T) {
	cfg := normalizeConfig(tracedConfig(""))
	ctx := withClientTrace(context.Background(), cfg)
	if ctx.Value(clientTraceKey{}) == nil {
		t.Fatal("enabled config must seed a trace")
	}
	if again := withClientTrace(ctx, cfg); again.Value(clientTraceKey{}) != ctx.Value(clientTraceKey{}) {
		t.Fatal("re-seeding must keep the existing trace")
	}
	off := withClientTrace(context.Background(), Config{})
	if off.Value(clientTraceKey{}) != nil {
		t.Fatal("disabled config must not seed a trace")
	}
}

func TestSampleDecision(t *testing.T) {
	defer func(orig func() float64) { sampleRand = orig }(sampleRand)
	sampleRand = func() float64 { return 0.42 }
	if !sampleDecision(1) {
		t.Fatal("ratio 1 must sample")
	}
	if sampleDecision(0) {
		t.Fatal("ratio 0 must not sample")
	}
	if !sampleDecision(0.5) {
		t.Fatal("0.42 < 0.5 must sample")
	}
	if sampleDecision(0.2) {
		t.Fatal("0.42 >= 0.2 must not sample")
	}
}

func TestTraceparentFlagsFollowSampling(t *testing.T) {
	cfg := normalizeConfig(Config{TracesEnabled: true, TracesSampleRatio: 0})
	req := httptest.NewRequest(http.MethodGet, "http://cube.app/x", nil)
	setTraceparent(context.Background(), req, cfg)
	if got := req.Header.Get("Traceparent"); !strings.HasSuffix(got, "-00") {
		t.Fatalf("ratio 0 must clear the sampled flag: %q", got)
	}
}

func TestNewConfigFromEnvTracing(t *testing.T) {
	cfg := NewConfigFromEnv()
	if cfg.TracesEnabled || cfg.TracesSampleRatio != 1 {
		t.Fatalf("tracing must default to off with ratio 1.0: %#v", cfg)
	}

	t.Setenv("CUBE_TRACES_ENABLED", "1")
	cfg = NewConfigFromEnv()
	if !cfg.TracesEnabled || cfg.TracesSampleRatio != 1 {
		t.Fatalf("enabled mismatch: %#v", cfg)
	}

	t.Setenv("OTEL_TRACES_SAMPLER", "parentbased_traceidratio")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "0.1")
	if cfg = NewConfigFromEnv(); cfg.TracesSampleRatio != 0.1 {
		t.Fatalf("ratio=%v, want 0.1", cfg.TracesSampleRatio)
	}

	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "7")
	if cfg = NewConfigFromEnv(); cfg.TracesSampleRatio != 1 {
		t.Fatalf("out-of-range arg must fall back to 1.0: %v", cfg.TracesSampleRatio)
	}

	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "bogus")
	if cfg = NewConfigFromEnv(); cfg.TracesSampleRatio != 1 {
		t.Fatalf("invalid arg must fall back to 1.0: %v", cfg.TracesSampleRatio)
	}

	t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "")
	if cfg = NewConfigFromEnv(); !cfg.TracesEnabled || cfg.TracesSampleRatio != 0 {
		t.Fatalf("always_off must propagate unsampled: %#v", cfg)
	}

	t.Setenv("OTEL_TRACES_SAMPLER", "parentbased_always_on")
	if cfg = NewConfigFromEnv(); cfg.TracesSampleRatio != 1 {
		t.Fatalf("always_on must keep ratio 1.0: %v", cfg.TracesSampleRatio)
	}

	t.Setenv("CUBE_TRACES_ENABLED", "bogus")
	if cfg = NewConfigFromEnv(); cfg.TracesEnabled {
		t.Fatal("invalid bool must stay disabled")
	}
}

func TestNormalizeClampsSampleRatio(t *testing.T) {
	if got := normalizeConfig(Config{TracesSampleRatio: 5}).TracesSampleRatio; got != 1 {
		t.Fatalf("ratio 5 normalized to %v, want 1", got)
	}
	if got := normalizeConfig(Config{TracesSampleRatio: -1}).TracesSampleRatio; got != 1 {
		t.Fatalf("ratio -1 normalized to %v, want 1", got)
	}
	if got := normalizeConfig(Config{TracesSampleRatio: 0.25}).TracesSampleRatio; got != 0.25 {
		t.Fatalf("ratio 0.25 normalized to %v, want 0.25", got)
	}
}

func TestWrapTransportWrapsBothClients(t *testing.T) {
	var calls atomic.Int32
	NewClient(Config{WrapTransport: func(rt http.RoundTripper) http.RoundTripper {
		calls.Add(1)
		return rt
	}})
	if got := calls.Load(); got != 2 {
		t.Fatalf("WrapTransport calls=%d, want 2 (control + data)", got)
	}
}
