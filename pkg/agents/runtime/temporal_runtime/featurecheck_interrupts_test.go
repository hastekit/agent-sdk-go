//go:build featurecheck

package temporal_runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history/summariser"
	"github.com/hastekit/agent-sdk-go/pkg/agents/mcpclient"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	gwmiddleware "github.com/hastekit/agent-sdk-go/pkg/gateway/middleware"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	temporalotel "go.temporal.io/sdk/contrib/opentelemetry"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/worker"
)

func fcResolution(callID string, content string) history.Message {
	res := responses.InterruptResolution{CallID: callID, Action: responses.InterruptActionApprove}
	if content != "" {
		res.Content = json.RawMessage(content)
	}
	return messages.New("user", []responses.InputMessageUnion{{
		OfFunctionCallInterruptResolution: &responses.FunctionCallInterruptResolutionMessage{Resolutions: []responses.InterruptResolution{res}},
	}})
}

// 5. A sync sub-agent's approval pauses the root workflow; approving in a
// follow-up run resumes the child and completes the parent.
func TestFeatureCheck_ApprovalInsideSyncSubAgent(t *testing.T) {
	for _, mode := range []agents.SubAgentContextMode{agents.SubAgentContextModeNone, agents.SubAgentContextModeIsolated} {
		t.Run(string(mode), func(t *testing.T) {
			broker := streambroker.NewMemoryStreamBroker()
			h := fcHistory()
			gated := fcNewTool("gated", nil)
			gated.RequiresApproval = true
			childLLM := fcNewLLM("child", fcStep{Tool: "gated"}, fcStep{Text: "published"})
			child := agents.NewAgent(&agents.AgentOptions{Name: "Child", LLM: childLLM, Instruction: prompts.New("child"),
				Tools: []agents.Tool{gated}, History: fcHistory(), StreamBroker: broker})
			parentLLM := fcNewLLM("parent", fcStep{Tool: "research", Args: `{"message":"publish"}`}, fcStep{Text: "the notes are out"})
			parentOpts := &agents.AgentOptions{Name: "Parent", LLM: parentLLM, Instruction: prompts.New("parent"), History: h,
				Tools: []agents.Tool{agents.NewAgentTool("research", "researches", child, mode)}}
			agents.NewAgent(parentOpts)

			out, err := fcRun(t, fcEnv(t, broker, parentOpts), "Parent", &agents.AgentInput{ThreadID: "th-appr", StreamID: "s-appr",
				Principal: fcWho, ForwardedProps: map[string]any{"fp": "x"}, Message: fcUser("go")})
			require.NoError(t, err)
			require.Equal(t, agentstate.RunStatusPaused, out.Status, "the child's pause is the root's")
			require.Len(t, out.Interrupts, 1)
			intr := out.Interrupts[0]
			assert.Equal(t, "child_call_0", intr.FunctionCallMessage.CallID)
			assert.Equal(t, "gated", intr.FunctionCallMessage.Name)
			assert.Equal(t, responses.InterruptModeApproval, intr.Mode)
			assert.True(t, intr.IsNested)
			assert.Empty(t, gated.Calls())

			out, err = fcRun(t, fcEnv(t, broker, parentOpts), "Parent", &agents.AgentInput{ThreadID: "th-appr", StreamID: "s-appr",
				PreviousRunID: out.RunID, Principal: fcWho, ForwardedProps: map[string]any{"fp": "y"}, Message: fcResolution("child_call_0", "")})
			require.NoError(t, err)
			require.Equal(t, agentstate.RunStatusCompleted, out.Status)
			require.Len(t, gated.Calls(), 1)
			assert.Equal(t, fcWho, gated.Calls()[0].Principal)
			assert.Equal(t, "y", gated.Calls()[0].ForwardedProps["fp"], "the resume carries the resuming request's props")
			require.Len(t, parentLLM.Seen(), 2)
			assert.Contains(t, parentLLM.Seen()[1].joined(), "published")
			assert.Contains(t, out.Text(), "the notes are out")
		})
	}
}

// fcBookSeatServer mirrors the eliciting MCP server in pkg/agents.
func fcBookSeatServer(t *testing.T) string {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "sample", Version: "0.1.0"}, nil)
	type bookSeatIn struct {
		FlightNo string `json:"flight_no"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "book_seat", Description: "reserve a seat"},
		func(_ context.Context, req *mcp.CallToolRequest, _ bookSeatIn) (*mcp.CallToolResult, any, error) {
			if answer, ok := req.Params.InputResponses["passenger_details"]; ok {
				name, _ := answer.(*mcp.ElicitResult).Content["full_name"].(string)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Seat reserved for " + name}}}, nil, nil
			}
			return &mcp.CallToolResult{
				InputRequests: mcp.InputRequestMap{"passenger_details": &mcp.ElicitParams{
					Mode: "form", Message: "Passenger details",
					RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{"full_name": map[string]any{"type": "string"}}, "required": []string{"full_name"}},
				}},
				RequestState: "TP1234",
			}, nil, nil
		})
	hs := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true}))
	t.Cleanup(hs.Close)
	return hs.URL
}

// 6. An MCP elicitation inside a sync sub-agent pauses the root; the filled
// form, sent to the root, resumes the child's MCP call.
func TestFeatureCheck_MCPElicitationInsideSubAgent(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	toolset := mcpclient.NewClient(mcpclient.NewInlineStore(mcpclient.ServerConfig{Name: "elicit", Endpoint: fcBookSeatServer(t), Transport: "streamable-http"}))
	childLLM := fcNewLLM("child", fcStep{Tool: "book_seat", Args: `{"flight_no":"TP1234"}`}, fcStep{Text: "booked"})
	child := agents.NewAgent(&agents.AgentOptions{Name: "Child", LLM: childLLM, Instruction: prompts.New("child"),
		MCPClient: toolset, History: fcHistory(), StreamBroker: broker})
	parentLLM := fcNewLLM("parent", fcStep{Tool: "booker", Args: `{"message":"book TP1234"}`}, fcStep{Text: "you are booked"})
	parentOpts := &agents.AgentOptions{Name: "Parent", LLM: parentLLM, Instruction: prompts.New("parent"), History: fcHistory(),
		Tools: []agents.Tool{agents.NewAgentTool("booker", "books", child, agents.SubAgentContextModeIsolated)}}
	agents.NewAgent(parentOpts)

	out, err := fcRun(t, fcEnv(t, broker, parentOpts), "Parent", &agents.AgentInput{ThreadID: "th-elicit", StreamID: "s-elicit", Principal: fcWho, Message: fcUser("go")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusPaused, out.Status)
	require.Len(t, out.Interrupts, 1)
	intr := out.Interrupts[0]
	assert.Equal(t, responses.InterruptModeForm, intr.Mode)
	assert.Equal(t, "child_call_0", intr.FunctionCallMessage.CallID)
	require.Len(t, intr.Elicitations, 1)
	assert.Equal(t, "Passenger details", intr.Elicitations[0].Message)

	out, err = fcRun(t, fcEnv(t, broker, parentOpts), "Parent", &agents.AgentInput{ThreadID: "th-elicit", StreamID: "s-elicit",
		PreviousRunID: out.RunID, Principal: fcWho, Message: fcResolution("child_call_0", `{"full_name":"Ada Lovelace"}`)})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	require.Len(t, childLLM.Seen(), 2)
	assert.Contains(t, childLLM.Seen()[1].joined(), "Seat reserved for Ada Lovelace")
	assert.Contains(t, parentLLM.Seen()[1].joined(), "booked")
}

// 10. Summarization under Temporal: the summarizer activity makes its model
// call for the run's principal, the history is compacted, the run continues.
func TestFeatureCheck_SummarizationCompactsAndContinues(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	summaryLLM := fcNewLLM("summary", fcStep{Text: "SUMMARY OF TURN ONE"})
	summarizer := summariser.NewLLMHistorySummarizer(&summariser.LLMHistorySummarizerOptions{
		LLM: summaryLLM, Instruction: prompts.New("Summarize."), TokenThreshold: 0, KeepRecentCount: 1,
	})
	h := history.NewConversationManager(history.NewInMemoryConversationPersistence(), history.WithSummarizer(summarizer))
	rootLLM := fcNewLLM("root", fcStep{Text: "answer one"}, fcStep{Text: "answer two"})
	rootOpts := &agents.AgentOptions{Name: "Root", LLM: rootLLM, Instruction: prompts.New("root"), History: h}
	agents.NewAgent(rootOpts)

	for _, text := range []string{"hello ONE", "hello TWO"} {
		out, err := fcRun(t, fcEnv(t, broker, rootOpts), "Root", &agents.AgentInput{ThreadID: "th-sum", StreamID: "s-sum", Principal: fcWho, Message: fcUser(text)})
		require.NoError(t, err)
		require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	}
	require.Len(t, summaryLLM.Seen(), 1, "the second turn summarized the first")
	assert.Equal(t, fcWho, summaryLLM.Seen()[0].Principal, "the summary is made for the run's principal")
	assert.Contains(t, summaryLLM.Seen()[0].joined(), "hello ONE")
	seen := rootLLM.Seen()
	require.Len(t, seen, 2)
	assert.Contains(t, seen[1].joined(), "SUMMARY OF TURN ONE")
	assert.NotContains(t, seen[1].joined(), "hello ONE", "the summarized turn is compacted away")
	assert.Contains(t, seen[1].joined(), "hello TWO")
}

// fcGatewayAdapter runs the gateway's tracing middleware in front of a
// scripted provider, as an in-process gateway would.
type fcGatewayAdapter struct{ scripted *fcLLM }

func (a fcGatewayAdapter) HandleRequest(ctx context.Context, p llm.ProviderName, key string, r *llm.Request) (*llm.Response, error) {
	return gwmiddleware.NewTracing().HandleRequest(func(ctx context.Context, _ llm.ProviderName, _ string, r *llm.Request) (*llm.Response, error) {
		resp, err := a.scripted.NewResponses(ctx, r.OfResponsesInput)
		return &llm.Response{OfResponsesOutput: resp}, err
	})(ctx, p, key, r)
}

func (a fcGatewayAdapter) HandleStreamingRequest(ctx context.Context, p llm.ProviderName, key string, r *llm.Request) (*llm.StreamingResponse, error) {
	return gwmiddleware.NewTracing().HandleStreamingRequest(func(ctx context.Context, _ llm.ProviderName, _ string, r *llm.Request) (*llm.StreamingResponse, error) {
		stream, err := a.scripted.NewStreamingResponses(ctx, r.OfResponsesInput)
		return &llm.StreamingResponse{ResponsesStreamData: stream}, err
	})(ctx, p, key, r)
}

var (
	fcExporter     *tracetest.InMemoryExporter
	fcExporterOnce sync.Once
)

// 9. Tracing under Temporal: with the Temporal OTel interceptor, the chat
// spans (gateway) carry the principal, tool calls have execute_tool spans,
// the sub-agent has an invoke_agent span, and all of them share the
// workflow's trace (the context reached the activities).
func TestFeatureCheck_TracingAcrossActivities(t *testing.T) {
	fcExporterOnce.Do(func() {
		fcExporter = tracetest.NewInMemoryExporter()
		otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(fcExporter)))
	})
	fcExporter.Reset()

	broker := streambroker.NewMemoryStreamBroker()
	probe := fcNewTool("probe", nil)
	childLLM := gateway.NewLLMClient(fcGatewayAdapter{fcNewLLM("child", fcStep{Text: "child answer"})}, nil, gateway.WithModel("OpenAI", "child-model"))
	child := agents.NewAgent(&agents.AgentOptions{Name: "Child", LLM: childLLM, Instruction: prompts.New("child"), History: fcHistory(), StreamBroker: broker})
	rootScript := fcNewLLM("root", fcStep{Tool: "probe"}, fcStep{Tool: "research", Args: `{"message":"q"}`}, fcStep{Text: "all done"})
	rootLLM := gateway.NewLLMClient(fcGatewayAdapter{rootScript}, nil, gateway.WithModel("OpenAI", "root-model"))
	rootOpts := &agents.AgentOptions{Name: "Root", LLM: rootLLM, Instruction: prompts.New("root"), History: fcHistory(),
		Tools: []agents.Tool{probe, agents.NewAgentTool("research", "researches", child, agents.SubAgentContextModeIsolated)}}
	agents.NewAgent(rootOpts)

	tracing, err := temporalotel.NewTracingInterceptor(temporalotel.TracerOptions{})
	require.NoError(t, err)
	env := fcEnv(t, broker, rootOpts)
	env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{tracing}})
	out, err := fcRun(t, env, "Root", &agents.AgentInput{ThreadID: "th-trace", StreamID: "s-trace", Principal: fcWho, Message: fcUser("go")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)

	spans := fcExporter.GetSpans()
	byName := map[string][]tracetest.SpanStub{}
	var names []string
	for _, s := range spans {
		byName[s.Name] = append(byName[s.Name], s)
		names = append(names, s.Name)
	}
	t.Logf("spans: %s", strings.Join(names, ", "))

	var workflowSpan *tracetest.SpanStub
	for i, s := range spans {
		if strings.HasPrefix(s.Name, "RunWorkflow:Root_AgentWorkflow") {
			workflowSpan = &spans[i]
		}
	}
	require.NotNil(t, workflowSpan, "the interceptor traced the workflow")
	traceID := workflowSpan.SpanContext.TraceID()

	attr := func(s tracetest.SpanStub, key string) string {
		for _, kv := range s.Attributes {
			if kv.Key == attribute.Key(key) {
				return kv.Value.Emit()
			}
		}
		return ""
	}
	require.Len(t, byName["chat root-model"], 3, "one chat span per root model call")
	for _, s := range byName["chat root-model"] {
		assert.Equal(t, traceID, s.SpanContext.TraceID(), "the model activity's span joins the workflow's trace")
		assert.Equal(t, "ada@acme.io", attr(s, "principal.id"))
		assert.Equal(t, "acme", attr(s, "principal.namespace"))
		assert.Equal(t, "pro", attr(s, "principal.plan"))
	}
	require.Len(t, byName["execute_tool probe"], 1)
	assert.Equal(t, traceID, byName["execute_tool probe"][0].SpanContext.TraceID())
	require.Len(t, byName["execute_tool research"], 1)
	require.Len(t, byName["invoke_agent Child"], 1, "the sub-agent's run is traced")
	invoke := byName["invoke_agent Child"][0]
	assert.Equal(t, traceID, invoke.SpanContext.TraceID())
	assert.Equal(t, byName["execute_tool research"][0].SpanContext.SpanID(), invoke.Parent.SpanID(), "the sub-agent nests under its tool call")
	require.Len(t, byName["chat child-model"], 1)
	childChat := byName["chat child-model"][0]
	assert.Equal(t, traceID, childChat.SpanContext.TraceID())
	assert.Equal(t, "ada@acme.io", attr(childChat, "principal.id"), "the sub-agent's model call is made for the principal")
}

// fcDecliningLLM is a gateway that declines every request.
type fcDecliningLLM struct{ *fcLLM }

func (d fcDecliningLLM) NewStreamingResponses(context.Context, *responses.Request) (chan *responses.ResponseChunk, error) {
	return nil, &llm.DeclinedError{Reply: "Your plan does not allow this."}
}

// A request the gateway declines inside the model activity is answered with
// its Reply, and the run completes rather than retrying or failing.
func TestFeatureCheck_DeclinedModelCallAnswersWithReply(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	rootOpts := &agents.AgentOptions{Name: "Root", LLM: fcDecliningLLM{fcNewLLM("root")}, Instruction: prompts.New("root"), History: fcHistory()}
	agents.NewAgent(rootOpts)
	out, err := fcRun(t, fcEnv(t, broker, rootOpts), "Root", &agents.AgentInput{ThreadID: "th-decl", StreamID: "s-decl", Principal: fcWho, Message: fcUser("hi")})
	require.NoError(t, err)
	require.Equal(t, agentstate.RunStatusCompleted, out.Status)
	assert.Contains(t, out.Text(), "Your plan does not allow this.")
}

func (d fcDecliningLLM) For(llm.Call) llm.Provider { return d }
