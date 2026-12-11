package agui

import (
	"context"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

var (
	aguiExporter     *tracetest.InMemoryExporter
	aguiExporterOnce sync.Once
)

// recordingSpans installs an in-memory exporter behind a parent-based sampler
// (the SDK default) as the global tracer provider. The packages' tracers bind
// to whichever provider is set first, so it is set once and reset per test.
func recordingSpans(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	aguiExporterOnce.Do(func() {
		aguiExporter = tracetest.NewInMemoryExporter()
		otel.SetTracerProvider(sdktrace.NewTracerProvider(
			sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())),
			sdktrace.WithSyncer(aguiExporter),
		))
	})
	aguiExporter.Reset()
	return aguiExporter
}

// A run's trace starts at invoke_agent. The handler reads the thread before
// the run exists, to resolve its session; that read must not turn up as a
// trace of its own next to every run.
func TestRunHasInvokeAgentAsItsOnlyRoot(t *testing.T) {
	exporter := recordingSpans(t)

	reply := func(text string) scriptedStep {
		return scriptedStep{
			chunks:   []*responses.ResponseChunk{messageAdded("msg"), textDelta("msg", text), messageDone("msg")},
			response: assistantTextResponse(text),
		}
	}
	llm := &scriptedLLM{steps: []scriptedStep{reply("one"), reply("two")}}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "Helper"}).WithLLM(llm)
	server := httptest.NewServer(NewHandler(registry{"Helper": agent}))
	defer server.Close()

	// Thread ids are per run of the test, so -count=N starts fresh.
	thread := fmt.Sprintf("thread-trace-%d", time.Now().UnixNano())

	// Two turns: the second reads a thread that has history.
	for _, msg := range []string{"hi", "again"} {
		postRun(t, server, "Helper", RunAgentInput{
			ThreadID: thread,
			Messages: []Message{{ID: msg, Role: RoleUser, Content: msg}},
		})
		agent.WaitForBackgroundTasks()
	}

	// The response ends at the run's last event, a moment before the run
	// returns and ends its invoke_agent span.
	rootsOf := func(spans []tracetest.SpanStub) []string {
		var roots []string
		for _, s := range spans {
			if !s.Parent.IsValid() {
				roots = append(roots, s.Name)
			}
		}
		return roots
	}
	require.Eventually(t, func() bool {
		return len(rootsOf(exporter.GetSpans())) >= 2
	}, 5*time.Second, 10*time.Millisecond, "both runs end their spans")

	spans := exporter.GetSpans()
	roots := rootsOf(spans)
	require.Equal(t, []string{"invoke_agent Helper", "invoke_agent Helper"}, roots, "every span outside a run's invoke_agent is a stray trace")

	// The runs themselves are still traced in full under their roots.
	rootIDs := map[trace.TraceID]bool{}
	for _, s := range spans {
		if !s.Parent.IsValid() {
			rootIDs[s.SpanContext.TraceID()] = true
		}
	}
	for _, s := range spans {
		require.True(t, rootIDs[s.SpanContext.TraceID()], "span %q is in a trace with no invoke_agent", s.Name)
	}
	require.Greater(t, len(spans), len(roots), "the runs' own history spans went missing")
}

// A request that is already traced keeps its reads in its own trace: there
// they are not strays, and dropping them would lose the request's telemetry.
func TestUntracedLeavesATracedRequestAlone(t *testing.T) {
	exporter := recordingSpans(t)
	ctx, request := otel.Tracer("test").Start(context.Background(), "POST /agents/{agent}/run")
	require.Equal(t, ctx, untraced(ctx))
	request.End()

	_, read := otel.Tracer("test").Start(untraced(context.Background()), "read")
	read.End()
	spans := exporter.GetSpans()
	require.Len(t, spans, 1, "a read on an untraced request was recorded")
	require.Equal(t, "POST /agents/{agent}/run", spans[0].Name)
}
