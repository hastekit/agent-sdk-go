package agui

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/attachments"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

// countingPersistence counts the reads that load a thread.
type countingPersistence struct {
	*history.InMemoryConversationPersistence
	loadMessages, pages atomic.Int32
}

func (p *countingPersistence) LoadMessages(ctx context.Context, who agents.Principal, threadID, previousRunID string) ([]history.ConversationMessage, error) {
	p.loadMessages.Add(1)
	return p.InMemoryConversationPersistence.LoadMessages(ctx, who, threadID, previousRunID)
}

func (p *countingPersistence) LoadTranscriptPage(ctx context.Context, who agents.Principal, threadID string, opts history.TranscriptPageOptions) (*history.TranscriptPage, error) {
	p.pages.Add(1)
	return p.InMemoryConversationPersistence.LoadTranscriptPage(ctx, who, threadID, opts)
}

func (p *countingPersistence) reset() {
	p.loadMessages.Store(0)
	p.pages.Store(0)
}

// sessionLLM answers every call and records the session it was handed.
type sessionLLM struct {
	mu       sync.Mutex
	sessions []string
}

func (s *sessionLLM) NewStreamingResponses(_ context.Context, call *agents.ModelCall, _ *responses.Request, cb func(*responses.ResponseChunk)) (*responses.Response, error) {
	s.mu.Lock()
	s.sessions = append(s.sessions, call.ConversationID)
	s.mu.Unlock()
	for _, c := range []*responses.ResponseChunk{messageAdded("msg"), textDelta("msg", "ok"), messageDone("msg")} {
		cb(c)
	}
	return assistantTextResponse("ok"), nil
}

func (s *sessionLLM) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[len(s.sessions)-1]
}

// A thread stored under a conversation other than its own id: a fork, or a
// thread whose first turn came from somewhere else.
func forkedThread(t *testing.T) (*countingPersistence, *history.CommonConversationManager) {
	t.Helper()
	persistence := &countingPersistence{InMemoryConversationPersistence: history.NewInMemoryConversationPersistence()}
	require.NoError(t, persistence.SaveMessages(t.Context(), principal.Principal{Namespace: "default"}, history.DefaultGroupID, "", false, "first", "", "forked-thread", "conversation", []history.Message{{ID: "first"}}, nil))
	return persistence, history.NewConversationManager(persistence)
}

// A text turn reads the thread once, in the run, and the run still hands its
// model the conversation the thread is stored under rather than the thread id
// the handler defaulted to.
func TestTextTurnReadsTheThreadOnlyInTheRun(t *testing.T) {
	persistence, manager := forkedThread(t)
	llm := &sessionLLM{}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "Helper", History: manager}).WithLLM(llm)
	server := httptest.NewServer(NewHandler(registry{"Helper": agent}))
	defer server.Close()

	persistence.reset()
	postRun(t, server, "Helper", RunAgentInput{
		ThreadID: "forked-thread",
		Messages: []Message{{ID: "u1", Role: RoleUser, Content: "hi"}},
	})
	agent.WaitForBackgroundTasks()

	require.EqualValues(t, 1, persistence.loadMessages.Load(), "the thread was read before the run as well as in it")
	require.EqualValues(t, 0, persistence.pages.Load())
	require.Equal(t, "conversation", llm.last(), "the run used the handler's default over the stored conversation")

	// A new thread's session is its own id, as an upload before its first
	// turn assumes.
	postRun(t, server, "Helper", RunAgentInput{
		ThreadID: "brand-new",
		Messages: []Message{{ID: "u2", Role: RoleUser, Content: "hi"}},
	})
	agent.WaitForBackgroundTasks()
	require.Equal(t, "brand-new", llm.last())
}

// A turn with an attachment is validated against the thread's session before
// the run, which takes one row, not the whole thread.
func TestAttachmentTurnLooksUpTheSessionInOneRow(t *testing.T) {
	persistence, manager := forkedThread(t)
	store, err := attachments.NewFileStore(t.TempDir(), attachments.FileStoreConfig{})
	require.NoError(t, err)
	defer store.Close()
	ref, err := store.Put(t.Context(), principal.Principal{Namespace: "default"}, "conversation", attachments.Upload{Filename: "notes.txt", MediaType: "text/plain", Content: strings.NewReader("shared")})
	require.NoError(t, err)

	llm := &sessionLLM{}
	agent := agents.NewAgent(&agents.AgentOptions{Name: "Helper", History: manager}).WithLLM(llm)
	server := httptest.NewServer(NewHandler(registry{"Helper": agent}, WithAttachmentStore(store)))
	defer server.Close()

	persistence.reset()
	postRun(t, server, "Helper", RunAgentInput{
		ThreadID: "forked-thread",
		Messages: []Message{{ID: "u1", Role: RoleUser, ContentParts: []ContentPart{
			{Type: "text", Text: "read this"},
			{Type: "document", Source: &ContentSource{Type: "url", Value: attachments.FileID(ref)}},
		}}},
	})
	agent.WaitForBackgroundTasks()

	require.EqualValues(t, 1, persistence.pages.Load(), "the session lookup did not use a one-row page")
	require.EqualValues(t, 1, persistence.loadMessages.Load(), "only the run should load the whole thread")
	require.Equal(t, "conversation", llm.last())
}
