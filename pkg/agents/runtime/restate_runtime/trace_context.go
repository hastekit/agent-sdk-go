package restate_runtime

import (
	"context"

	restate "github.com/restatedev/sdk-go"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// TraceContext is a W3C trace context (traceparent, tracestate, baggage)
// carried in an invocation's input.
//
// Restate does not reliably carry the caller's span into the handler. The
// handler's context gets whatever traceparent the Restate server put on the
// attempt: nothing when the server does not trace, so every span a step opens
// starts a trace of its own, or the server's own attempt span, which is new on
// every attempt and is only in a backend if the server exports to it. Either
// way the run's spans do not sit under the invoke_agent span that started it.
// So the caller's span travels in the input, and the handler puts it back.
//
// The carrier is fixed for the invocation, so every attempt and every replay
// sees the same parent, and an invocation sent from the handler can pass it on
// without the journaled send changing between attempts.
type TraceContext map[string]string

// traceContextPropagator is fixed rather than the global one: the carrier is
// part of the journaled input, and its shape should not depend on how the host
// configured OpenTelemetry.
var traceContextPropagator = propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})

// InjectTraceContext captures ctx's span for an invocation's input. It returns
// nil when ctx has no valid span.
func InjectTraceContext(ctx context.Context) TraceContext {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return nil
	}
	carrier := propagation.MapCarrier{}
	traceContextPropagator.Inject(ctx, carrier)
	if len(carrier) == 0 {
		return nil
	}
	return TraceContext(carrier)
}

type traceContextKey struct{}

// WithTraceContext makes tc the parent of every span opened on restateCtx,
// including inside its run steps, replacing whatever the Restate server sent.
// tc is also kept on the context, for TraceContextFrom to pass on. An empty
// or invalid tc leaves restateCtx as it was.
func WithTraceContext[T restate.Context](restateCtx T, tc TraceContext) T {
	if len(tc) == 0 {
		return restateCtx
	}
	ctx := traceContextPropagator.Extract(context.Context(restateCtx), propagation.MapCarrier(tc))
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return restateCtx
	}
	return restate.WrapContext(restateCtx, context.WithValue(ctx, traceContextKey{}, tc))
}

// TraceContextFrom returns the carrier WithTraceContext put on ctx, for an
// invocation sent from the handler. It is the input's carrier, not ctx's
// current span: a span opened in the handler gets a new id on every attempt,
// and a send whose input changed between attempts does not match its journal
// entry.
func TraceContextFrom(ctx context.Context) TraceContext {
	tc, _ := ctx.Value(traceContextKey{}).(TraceContext)
	return tc
}
