package agui

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A finished task's progress replays from its own stream, then the stream ends.
func TestTaskStreamReplaysProgress(t *testing.T) {
	agent := agents.NewAgent(&agents.AgentOptions{Name: "Helper"})
	broker := agent.StreamBroker()
	require.NotNil(t, broker)
	ctx := context.Background()
	streamID := agents.StreamIDForTask("default", "thread-1", "task-1")

	reporter := agents.NewStreamProgressReporter(broker, streamID, "call-1", "index")
	require.NotNil(t, reporter)
	sub, err := broker.Subscribe(ctx, streamID)
	require.NoError(t, err)
	reporter.Report(ctx, agents.ToolProgress{Progress: 1, Total: 2, Message: "indexed half"})
	reporter.Report(ctx, agents.ToolProgress{Progress: 2, Total: 2, Message: "indexed all"})
	require.NoError(t, broker.Close(ctx, streamID))
	for range sub {
	}

	server := httptest.NewServer(NewHandler(registry{"Helper": agent}))
	defer server.Close()

	res, err := http.Get(server.URL + "/agents/Helper/threads/thread-1/tasks/task-1/stream")
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, streamID, res.Header.Get("X-Stream-Id"))

	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body), CustomNameToolProgress)
	assert.Contains(t, string(body), "indexed half")
	assert.Contains(t, string(body), "indexed all")
}

// A task with nothing published answers at once instead of waiting.
func TestTaskStreamWithoutProgressIsNoContent(t *testing.T) {
	agent := agents.NewAgent(&agents.AgentOptions{Name: "Helper"})
	server := httptest.NewServer(NewHandler(registry{"Helper": agent}))
	defer server.Close()

	res, err := http.Get(server.URL + "/agents/Helper/threads/thread-1/tasks/missing/stream")
	require.NoError(t, err)
	defer res.Body.Close()
	assert.Equal(t, http.StatusNoContent, res.StatusCode)
}

// A sub-agent task names the thread its agent runs in.
func TestBackgroundTaskStartedCarriesAgentThread(t *testing.T) {
	events := NewTranslator("thread-1", "run-1").Translate(&responses.ResponseChunk{
		OfBackgroundTaskStarted: &responses.ChunkBackgroundTask[constants.ChunkTypeBackgroundTaskStarted]{
			TaskID:        "task-1",
			CallID:        "call-1",
			ToolName:      "spawn_self",
			AgentThreadID: "child-thread",
		},
	})
	require.Len(t, events, 1)
	custom, ok := events[0].(*CustomEvent)
	require.True(t, ok)
	assert.Equal(t, "child-thread", custom.Value.(map[string]any)["agentThreadId"])
}
