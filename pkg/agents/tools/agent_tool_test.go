package tools_test

import (
	"context"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

func TestAgentToolKeepsSubAgentThreadsInCallerNamespace(t *testing.T) {
	ctx := context.Background()
	store := history.NewInMemoryConversationPersistence()
	sub := newTestAgent(t, "researcher", "found it", store)
	tool := tools.NewAgentTool("research", "Research a topic", sub, tools.SubAgentContextModeNone, tools.WithoutTracing)

	// The caller's own thread, a routine's, owns the shared session.
	require.NoError(t, store.SaveMessages(ctx, principal.Principal{Namespace: "tenant"}, "routine-1", "", false, "parent-run", "", "parent", "session", nil, nil))

	call := toolCall("research", `{"message":"look this up"}`, "parent")
	call.ConversationID = "session"
	resp, err := tool.Execute(ctx, call)
	require.NoError(t, err)
	output := *resp.Output.OfString
	require.True(t, strings.HasPrefix(output, "found it"))
	threadID := strings.TrimSpace(output[strings.LastIndex(output, "Thread ID:")+len("Thread ID:"):])

	rows, err := history.LoadTranscript(ctx, store, principal.Principal{Namespace: "tenant"}, threadID)
	require.NoError(t, err)
	require.NotEmpty(t, rows, "sub-agent thread is stored in the caller's namespace")
	require.Equal(t, "routine-1", rows[0].GroupID, "in the caller's group; only the parent thread links the two")
	require.Equal(t, "parent", rows[0].ParentThreadID)
	require.True(t, rows[0].Hidden)
}

// A sub-agent's thread goes into the group the call names — the calling
// thread's, as the agent loop sets it — whether the call waits for the answer
// or not; parent_thread_id is always the calling thread.
func TestAgentToolsGroupSubAgentThreadsByTheCallsGroupID(t *testing.T) {
	ctx := context.Background()
	store := history.NewInMemoryConversationPersistence()
	sub := newTestAgent(t, "researcher", "found it", store)

	sync := tools.NewAgentTool("research", "Research a topic", sub, tools.SubAgentContextModeNone)
	call := toolCall("research", `{"message":"look this up"}`, "parent")
	call.GroupID = "group-from-call"
	resp, err := sync.Execute(ctx, call)
	require.NoError(t, err)
	syncThread := threadIDFrom(t, *resp.Output.OfString)

	async := tools.NewAsyncAgentTool("research", "Research a topic", sub, tools.SubAgentContextModeNone)
	asyncCall := toolCall("research", `{"message":"and this"}`, "parent")
	asyncCall.CallID = "call_async"
	asyncCall.GroupID = "group-from-call"
	started, err := async.Execute(ctx, asyncCall)
	require.NoError(t, err)
	asyncThread := threadIDFrom(t, awaitTask(t, async, started, asyncCall))

	for _, threadID := range []string{syncThread, asyncThread} {
		rows, err := history.LoadTranscript(ctx, store, principal.Principal{Namespace: "tenant"}, threadID)
		require.NoError(t, err)
		require.NotEmpty(t, rows)
		require.Equal(t, "group-from-call", rows[0].GroupID)
		require.Equal(t, "parent", rows[0].ParentThreadID)
	}
}
