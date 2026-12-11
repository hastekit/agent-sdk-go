package agents_test

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// metaRecorder keeps the meta of every row saved.
type metaRecorder struct {
	*history.InMemoryConversationPersistence
	metas []map[string]any
}

func (m *metaRecorder) SaveMessages(ctx context.Context, namespace, groupID, parentThreadID string, hidden bool, runID, previousRunID, threadID, conversationID string, messages []history.Message, meta map[string]any) error {
	m.metas = append(m.metas, meta)
	return m.InMemoryConversationPersistence.SaveMessages(ctx, namespace, groupID, parentThreadID, hidden, runID, previousRunID, threadID, conversationID, messages, meta)
}

// A run's RunContext is for its templates and tools; it is not saved with
// the run's messages.
func TestRunContextIsNotSaved(t *testing.T) {
	store := &metaRecorder{InMemoryConversationPersistence: history.NewInMemoryConversationPersistence()}
	model := &scriptedLLM{script: []*responses.Response{textResponse("done")}}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "main", History: history.NewConversationManager(store)}).WithLLM(model)

	runAgent(t, agent, &agents.AgentInput{Namespace: "test", ThreadID: "thread", Message: userMessage("hi"),
		RunContext: map[string]any{"Header": map[string]string{"X_Account_Id": "amg1"}}})

	require.NotEmpty(t, store.metas)
	for _, meta := range store.metas {
		require.NotContains(t, meta, history.RunContextMetaKey)
		require.Equal(t, "main", meta[history.AgentMetaKey])
	}
}
