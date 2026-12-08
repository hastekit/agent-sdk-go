package agui

import (
	"context"
	"encoding/binary"
	"math/rand/v2"

	"go.opentelemetry.io/otel/trace"
)

// untraced returns ctx for the run handler's own bookkeeping reads: resolving
// the thread's session, checking the client tools it is paused on.
//
// The run's trace starts at invoke_agent, which Execute opens; these reads
// happen before it exists. With the request's context they would each land in
// a trace of their own, a lone history span beside every run. They are given
// a parent that is valid but not sampled instead, which a parent-based sampler
// (the SDK default, and telemetry.NewProvider's) follows by recording nothing.
//
// A request that is already traced — the host wrapped the handler in a server
// span, or the caller sent a traceparent — is left alone: there the reads sit
// in the request's trace beside the run, which is where they belong.
//
// Only the reads get this context. The run is started with the request's own,
// so its spans are untouched.
func untraced(ctx context.Context) context.Context {
	if trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}
	var tid trace.TraceID
	var sid trace.SpanID
	binary.BigEndian.PutUint64(tid[:8], rand.Uint64()|1)
	binary.BigEndian.PutUint64(tid[8:], rand.Uint64())
	binary.BigEndian.PutUint64(sid[:], rand.Uint64()|1)
	return trace.ContextWithSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: tid,
		SpanID:  sid,
		// TraceFlags left zero: not sampled.
	}))
}
