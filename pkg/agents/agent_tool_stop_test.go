package agents_test

import (
	"context"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/local_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	agenttools "github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/assert"
)

// Stopping a run stops the sync sub-agent it is waiting on: the sub-agent's
// running tool is cancelled and it makes no further model call.
func TestStoppingARunStopsItsSyncSubAgent(t *testing.T) {
	const streamID = "stop-cascade"
	broker := streambroker.NewMemoryStreamBroker()
	started := make(chan struct{})
	childCancelled := make(chan struct{})
	slow := newFakeTool("slow", false, "slow done")
	slow.execute = func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		close(started)
		select {
		case <-ctx.Done():
			close(childCancelled)
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return agents.ToolCallResult(call, "slow done"), nil
		}
	}
	newAgent := func(opts *agents.AgentOptions, model agents.LLM) *agents.Agent {
		if opts.StreamBroker == nil {
			opts.StreamBroker = streambroker.NewMemoryStreamBroker()
		}
		opts.Runtime = local_runtime.NewLocalRuntime(opts.StreamBroker)
		return agents.NewAgent(opts).WithLLM(model)
	}
	childLLM := &scriptedLLM{script: []*responses.Response{toolCallResponse("call_slow", "slow", "{}"), textResponse("child done")}}
	child := newAgent(&agents.AgentOptions{Name: "child", Tools: []agents.Tool{slow}}, childLLM)
	parentLLM := &scriptedLLM{script: []*responses.Response{toolCallResponse("call_delegate", "child_agent", `{"message":"go slow"}`)}}
	parent := newAgent(&agents.AgentOptions{Name: "parent", StreamBroker: broker,
		History: history.NewConversationManager(history.NewInMemoryConversationPersistence()),
		Tools:   []agents.Tool{agenttools.NewAgentTool("child_agent", "delegate", child, agenttools.SubAgentContextModeIsolated)},
	}, parentLLM)

	go func() {
		<-started
		_ = broker.Stop(context.Background(), streamID)
	}()
	out := runAgent(t, parent, &agents.AgentInput{ThreadID: "thread-stop-cascade", StreamID: streamID, Message: userMessage("go")})
	requireStatus(t, out, agentstate.RunStatusCompleted)
	assert.Contains(t, messagesText(out.Output), "Cancelled by user")

	select {
	case <-childCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the sub-agent's running tool was not cancelled by the stop")
	}
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 1, childLLM.callCount(), "the stopped sub-agent made no further model call")
}
