// Copyright (c) 2026 Tencent Inc.
// SPDX-License-Identifier: Apache-2.0

package cubesandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	mrand "math/rand/v2"
	"net/http"
)

// The SDK never exports spans itself. When tracing is enabled it attaches a
// W3C traceparent header to control- and data-plane requests so the
// server-side spans (CubeAPI, CubeProxy and everything downstream) join one
// trace per SDK operation. See docs/guide/tracing.md.

type clientTraceKey struct{}

// clientTrace is the trace identity shared by every request that belongs to
// one top-level SDK operation, such as all creates issued by a single Clone.
type clientTrace struct {
	traceID string // 32 lowercase hex chars
	sampled bool
}

// withClientTrace seeds ctx with a fresh root trace when tracing is enabled
// and ctx does not carry one yet. Multi-request operations call this at entry
// so all downstream requests share one trace ID; single-request operations
// rely on the per-request fallback in setTraceparent.
func withClientTrace(ctx context.Context, cfg Config) context.Context {
	if !cfg.TracesEnabled {
		return ctx
	}
	if ctx.Value(clientTraceKey{}) != nil {
		return ctx
	}
	t := newClientTrace(cfg.TracesSampleRatio)
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, clientTraceKey{}, t)
}

func newClientTrace(ratio float64) *clientTrace {
	traceID, ok := randomHex(16)
	if !ok {
		return nil
	}
	return &clientTrace{traceID: traceID, sampled: sampleDecision(ratio)}
}

// setTraceparent injects the W3C traceparent header. Requests whose ctx
// carries no operation trace get a root trace of their own. An existing
// header (set by the caller or by an OpenTelemetry transport) always wins,
// and tracing failures never affect the request.
func setTraceparent(ctx context.Context, req *http.Request, cfg Config) {
	if !cfg.TracesEnabled || req.Header.Get("Traceparent") != "" {
		return
	}
	t, _ := ctx.Value(clientTraceKey{}).(*clientTrace)
	if t == nil {
		if t = newClientTrace(cfg.TracesSampleRatio); t == nil {
			return
		}
	}
	spanID, ok := randomHex(8)
	if !ok {
		return
	}
	req.Header.Set("Traceparent", t.traceparent(spanID))
}

func (t *clientTrace) traceparent(spanID string) string {
	flags := "00"
	if t.sampled {
		flags = "01"
	}
	return "00-" + t.traceID + "-" + spanID + "-" + flags
}

func randomHex(n int) (string, bool) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", false
	}
	return hex.EncodeToString(buf), true
}

// sampleRand is a variable so tests can make sampling decisions deterministic.
var sampleRand = mrand.Float64

// sampleDecision applies traceidratio semantics: ratio >= 1 always samples,
// ratio <= 0 never samples. Out-of-range configured ratios are normalized to
// 1.0 in normalizeConfig, mirroring the server-side fallback documented in
// docs/guide/tracing.md.
func sampleDecision(ratio float64) bool {
	if ratio >= 1 {
		return true
	}
	if ratio <= 0 {
		return false
	}
	return sampleRand() < ratio
}
