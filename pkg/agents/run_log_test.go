package agents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/logattrs"
)

// syncBuffer is a log destination written from the run's goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines(t *testing.T) []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(b.buf.Bytes()), []byte("\n")) {
		var m map[string]any
		require.NoError(t, json.Unmarshal(line, &m))
		out = append(out, m)
	}
	return out
}

// A run logs its start and end, each model call and each tool call, and every
// record logged inside it, a tool's own included, names the run.
func TestRunLogsEveryStepWithItsRunID(t *testing.T) {
	logs := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(logattrs.Handler(slog.NewJSONHandler(logs, nil))))
	t.Cleanup(func() { slog.SetDefault(prev) })

	model := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_1", "lookup", "{}"),
		textResponse("done"),
	}}
	lookup := newFakeTool("lookup", false, "found")
	lookup.execute = func(ctx context.Context, params *agents.ToolCall) (*agents.ToolCallResponse, error) {
		slog.InfoContext(ctx, "looking it up")
		return &agents.ToolCallResponse{FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
			ID: params.ID, CallID: params.CallID, Output: responses.FunctionCallOutputContentUnion{OfString: &[]string{"found"}[0]},
		}}, nil
	}
	agent := newScriptedAgent("main", model, nil, nil, []agents.Tool{lookup}, nil)
	out := runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "amg1-ada@acme.io"}, ThreadID: "thread-logs", Message: userMessage("look it up")})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	byMessage := map[string][]map[string]any{}
	for _, line := range logs.lines(t) {
		require.Equal(t, out.RunID, line["run_id"], "%v", line)
		require.NotContains(t, line, "namespace")
		byMessage[line["msg"].(string)] = append(byMessage[line["msg"].(string)], line)
	}
	require.Len(t, byMessage["agent run started"], 1)
	require.Len(t, byMessage["model call finished"], 2)
	require.Len(t, byMessage["tool call finished"], 1)
	require.Len(t, byMessage["agent run finished"], 1)

	started := byMessage["agent run started"][0]
	require.Equal(t, "main", started["agent"])
	require.Equal(t, "thread-logs", started["thread_id"])
	require.Equal(t, "completed", byMessage["agent run finished"][0]["status"])
	tool := byMessage["tool call finished"][0]
	require.Equal(t, "lookup", tool["tool_name"])
	require.Equal(t, "call_1", tool["tool_call_id"])
	own := byMessage["looking it up"]
	require.Len(t, own, 1)
	require.Equal(t, "lookup", own[0]["tool_name"], "a tool's own record says which call it is")
}
