package temporal_runtime_test

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/temporal_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// chunkProvider streams one message.
type chunkProvider struct{ llm.Provider }

func (chunkProvider) NewStreamingResponses(context.Context, *responses.Request) (chan *responses.ResponseChunk, error) {
	ch := make(chan *responses.ResponseChunk, 2)
	ch <- &responses.ResponseChunk{OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{
		Item: responses.ChunkOutputItemData{Type: "message", Id: responses.NewOutputItemMessageID(),
			Content: &responses.ChunkOutputItemContent{{OfOutputText: &responses.OutputTextContent{Text: "hello"}}}},
	}}
	ch <- &responses.ResponseChunk{OfResponseCompleted: &responses.ChunkResponse[constants.ChunkTypeResponseCompleted]{}}
	close(ch)
	return ch, nil
}

// The model activity publishes chunks on the stream the call carries — the
// run's, which clients subscribe to — not on the workflow id, which is the
// run's execution and no client's channel.
func TestTemporalLLMActivityPublishesOnTheCallsStream(t *testing.T) {
	ctx := context.Background()
	broker := streambroker.NewMemoryStreamBroker()
	onStream, err := broker.Subscribe(ctx, "thread-stream")
	require.NoError(t, err)
	onWorkflow, err := broker.Subscribe(ctx, "default-test-workflow-id")
	require.NoError(t, err)

	fn := temporal_runtime.NewTemporalLLM(chunkProvider{}, broker).NewStreamingResponsesActivity
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	env.RegisterActivity(fn)
	_, err = env.ExecuteActivity(fn, &responses.Request{}, &agents.ModelCall{StreamID: "thread-stream"})
	require.NoError(t, err)

	require.NoError(t, broker.Close(ctx, "thread-stream"))
	require.NoError(t, broker.Close(ctx, "default-test-workflow-id"))
	var published, misplaced int
	for range onStream {
		published++
	}
	for range onWorkflow {
		misplaced++
	}
	require.Positive(t, published, "chunks reach the run's stream")
	require.Zero(t, misplaced, "nothing goes to the workflow id")
}

// A run started without a stream does not stream: the workflow id is the run's
// execution, not a channel, so nothing is published on it in the stream's
// place — as a local run without a stream publishes nothing.
func TestTemporalWorkflowWithoutAStreamPublishesNothing(t *testing.T) {
	ctx := context.Background()
	broker := streambroker.NewMemoryStreamBroker()
	const workflowID = "default-test-workflow-id"
	onWorkflow, err := broker.Subscribe(ctx, workflowID)
	require.NoError(t, err)

	a := temporal_runtime.NewTemporalAgent(nil, &agents.AgentOptions{
		Name: "quiet", LLM: chunkProvider{}, Instruction: prompts.New("You are quiet."),
		History: history.NewConversationManager(history.NewInMemoryConversationPersistence()),
	}, broker)
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	for name, fn := range a.GetActivities() {
		env.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
	}
	for name, fn := range a.GetWorkflows() {
		env.RegisterWorkflowWithOptions(fn, workflow.RegisterOptions{Name: name})
	}
	env.ExecuteWorkflow("quiet_AgentWorkflow", &agents.AgentInput{
		Principal: agents.Principal{Namespace: "tenant"}, ThreadID: "thread",
		Message: messages.New("user", []responses.InputMessageUnion{responses.UserMessage("hi")}),
	})
	require.NoError(t, env.GetWorkflowError())
	var out agents.AgentOutput
	require.NoError(t, env.GetWorkflowResult(&out))
	require.Equal(t, "hello", out.Text(), "the run itself is unaffected")

	require.NoError(t, broker.Close(ctx, workflowID))
	var misplaced int
	for range onWorkflow {
		misplaced++
	}
	require.Zero(t, misplaced, "nothing is published on the workflow id")
}
