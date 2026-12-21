package agents_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/middleware"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

// targetRecordingLLM is a scriptedLLM that notes where each call was sent.
type targetRecordingLLM struct {
	*scriptedLLM
	mu      sync.Mutex
	targets []string
}

func (l *targetRecordingLLM) NewStreamingResponses(ctx context.Context, call *agents.ModelCall, in *responses.Request, cb func(*responses.ResponseChunk)) (*responses.Response, error) {
	l.mu.Lock()
	l.targets = append(l.targets, call.Target)
	l.mu.Unlock()
	return l.scriptedLLM.NewStreamingResponses(ctx, call, in, cb)
}

// A run decides once, on its first call, and keeps the model through its tool
// loop; the next run decides again. Each reply records the routing behind it.
func TestRouterDecidesOncePerRun(t *testing.T) {
	ctx := t.Context()
	persistence := history.NewInMemoryConversationPersistence()
	manager := history.NewConversationManager(persistence)
	llm := &targetRecordingLLM{scriptedLLM: &scriptedLLM{script: []*responses.Response{
		toolCallResponse("c1", "lookup", "{}"), textResponse("planned"), textResponse("hello"),
	}}}

	decided := []string{"OpenAI/gpt-5.5", "Anthropic/claude-haiku-5-5"}
	decisions := 0
	router := middleware.NewRouter(middleware.DeciderFunc(func(ctx context.Context, call *agents.ModelCall, r *responses.Request) (responses.Routing, error) {
		require.Zero(t, call.LoopIteration, "decided on the run's first call")
		target := decided[decisions]
		decisions++
		return responses.Routing{Target: target, Tier: "tier", Reason: "test"}, nil
	}))
	a := agents.NewAgent(&agents.AgentOptions{
		Name: "router", History: manager, StreamBroker: streambroker.NewMemoryStreamBroker(),
		Tools:       []agents.Tool{newFakeTool("lookup", false, "found")},
		Middlewares: []agents.Middleware{router},
	}).WithLLM(llm)

	for _, text := range []string{"plan the week", "hi"} {
		_, err := a.ExecuteLocal(ctx, &agents.AgentInput{Principal: agents.Principal{Namespace: "ns"}, ThreadID: "thread", Message: userMessage(text)})
		require.NoError(t, err)
	}

	require.Equal(t, 2, decisions)
	require.Equal(t, []string{"OpenAI/gpt-5.5", "OpenAI/gpt-5.5", "Anthropic/claude-haiku-5-5"}, llm.targets)

	rows, err := persistence.LoadTranscript(ctx, principal.Principal{Namespace: "ns"}, "thread")
	require.NoError(t, err)
	var routings []responses.Routing
	for _, row := range rows {
		for _, m := range row.Messages {
			if m.SenderID == "router" && m.Generation == nil {
				t.Fatalf("reply %s has no generation", m.ID)
			}
			if m.SenderID == "router" {
				routings = append(routings, *m.Generation.Routing)
			}
		}
	}
	require.Equal(t, []responses.Routing{
		{Target: "OpenAI/gpt-5.5", Tier: "tier", Reason: "test"},
		{Target: "OpenAI/gpt-5.5", Tier: "tier", Reason: "test", Pinned: true},
		{Target: "Anthropic/claude-haiku-5-5", Tier: "tier", Reason: "test"},
	}, routings)
}

// The run's choice survives a round trip through the persisted run state, so
// a resumed or replayed run keeps it.
func TestRunStateKeepsRoutes(t *testing.T) {
	state := agentstate.NewRunState()
	state.Routes = map[string]responses.Routing{"planner": {Target: "OpenAI/gpt-5.5", Tier: "strong", Confidence: 0.9}}
	loaded := agentstate.LoadRunStateFromMeta(roundTrip(t, state.ToMeta()))
	require.Equal(t, state.Routes, loaded.Routes)
}

// roundTrip passes meta through JSON, as a persistence layer would.
func roundTrip(t *testing.T, meta map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(meta)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

// Durable runtimes pass the call to the model step, and its reply back, as
// JSON; the routing must survive both ways.
func TestRoutingCrossesTheDurableBoundary(t *testing.T) {
	routing := &responses.Routing{Target: "OpenAI/gpt-5.5", Tier: "strong", Confidence: 0.9, Reason: "decided", Pinned: true}

	b, err := json.Marshal(&agents.ModelCall{Routing: routing})
	require.NoError(t, err)
	var call agents.ModelCall
	require.NoError(t, json.Unmarshal(b, &call))
	require.Equal(t, routing, call.Routing)

	b, err = json.Marshal(&responses.Response{Routing: routing})
	require.NoError(t, err)
	var resp responses.Response
	require.NoError(t, json.Unmarshal(b, &resp))
	require.Equal(t, routing, resp.Routing)
}
