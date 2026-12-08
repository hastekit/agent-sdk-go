package restate_runtime

import (
	"context"
	"encoding/json"
	"testing"

	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/mocks"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestInjectTraceContext_NoSpanCarriesNothing(t *testing.T) {
	require.Nil(t, InjectTraceContext(context.Background()))
}

// The run's spans are opened on the workflow's Restate context, in the handler
// and inside run steps. Whatever the Restate server sent, they have to come out
// as children of the caller's span, in the caller's trace.
func TestWithTraceContext_ParentsTheRunUnderTheCallersSpan(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter)).Tracer("test")

	callerCtx, caller := tracer.Start(context.Background(), "invoke_agent Root_Agent")
	tc := InjectTraceContext(callerCtx)
	caller.End()
	require.NotEmpty(t, tc["traceparent"])

	// The carrier crosses the ingress call inside the input.
	raw, err := json.Marshal(&WorkflowInput{TraceContext: tc})
	require.NoError(t, err)
	var decoded WorkflowInput
	require.NoError(t, json.Unmarshal(raw, &decoded))

	// The handler's context, as Restate built it: here, one that carries
	// no span at all, the case of a server that does not trace.
	mockCtx := mocks.NewMockContext(t)
	mockCtx.On("Value", mock.Anything).Return(nil).Maybe()
	var wrapped context.Context
	mockCtx.On("Wrap", mock.Anything).Run(func(args mock.Arguments) {
		wrapped = args.Get(0).(context.Context)
	}).Return(mockCtx).Once()

	WithTraceContext[restate.Context](restate.WithMockContext(mockCtx), decoded.TraceContext)
	require.NotNil(t, wrapped, "the handler context was not wrapped")

	_, step := tracer.Start(wrapped, "execute_tool bash")
	step.End()

	spans := exporter.GetSpans()
	require.Len(t, spans, 2)
	parent, child := spans[0], spans[1]
	require.Equal(t, parent.SpanContext.TraceID(), child.SpanContext.TraceID(), "the step started a trace of its own")
	require.Equal(t, parent.SpanContext.SpanID(), child.Parent.SpanID(), "the step is not a child of the caller's span")

	require.Equal(t, decoded.TraceContext, TraceContextFrom(wrapped), "a send from the handler has to pass the input's carrier on unchanged")
}

func TestWithTraceContext_NoCarrierLeavesTheContextAlone(t *testing.T) {
	mockCtx := mocks.NewMockContext(t) // no Wrap expected
	mockCtx.On("Value", mock.Anything).Return(nil).Maybe()
	got := WithTraceContext[restate.Context](restate.WithMockContext(mockCtx), nil)
	require.False(t, trace.SpanContextFromContext(got).IsValid())

	got = WithTraceContext[restate.Context](restate.WithMockContext(mockCtx), TraceContext{"traceparent": "garbage"})
	require.Nil(t, TraceContextFrom(got))
}
