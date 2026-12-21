package history

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"go.opentelemetry.io/otel/attribute"
)

// inMemoryMessage represents a message with its ordering metadata
type inMemoryMessage struct {
	GroupID        string
	ParentThreadID string
	Hidden         bool
	RunID          string
	PreviousRunID  string
	ThreadID       string
	ConversationID string
	Namespace      string
	Messages       []Message
	Meta           map[string]any
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// inMemoryThread represents a thread with its message chain
type inMemoryThread struct {
	GroupID        string
	ParentThreadID string
	Hidden         bool
	ThreadID       string
	ConversationID string
	OriginRunID    string
	LastRunID      string
	Namespace      string
	CreatedAt      time.Time
}

// inMemorySummary represents a conversation summary
type inMemorySummary struct {
	ID                  string
	ThreadID            string
	Namespace           string
	SummaryMessage      messages.Message
	LastSummarizedRunID string
	CreatedAt           time.Time
	Meta                map[string]any
}

// InMemoryConversationPersistence is a simple in-memory implementation of ConversationPersistenceAdapter
type InMemoryConversationPersistence struct {
	mu sync.RWMutex

	// messages indexed by messageID
	messages map[string]*inMemoryMessage
	// threads indexed by threadID
	threads map[string]*inMemoryThread
	// summaries indexed by threadID (latest summary per thread)
	summaries map[string]*inMemorySummary
	// messagesByThread: threadID -> ordered list of messageIDs
	messagesByThread map[string][]string
}

// NewInMemoryConversationPersistence creates a new in-memory conversation persistence adapter
func NewInMemoryConversationPersistence() *InMemoryConversationPersistence {
	return &InMemoryConversationPersistence{
		messages:         make(map[string]*inMemoryMessage),
		threads:          make(map[string]*inMemoryThread),
		summaries:        make(map[string]*inMemorySummary),
		messagesByThread: make(map[string][]string),
	}
}

// NewConversationID generates a unique ID for a conversation
func (p *InMemoryConversationPersistence) NewConversationID(ctx context.Context) string {
	return uuid.NewString()
}

// NewRunID generates a unique ID for a run
func (p *InMemoryConversationPersistence) NewRunID(ctx context.Context) string {
	return uuid.NewString()
}

// Now reads the wall clock. There is no replay in process, so there is nothing
// to repeat.
func (p *InMemoryConversationPersistence) Now(ctx context.Context) time.Time {
	return time.Now().UTC()
}

// LoadMessages retrieves all messages up to and including the previousRunID
func (p *InMemoryConversationPersistence) LoadMessages(ctx context.Context, who principal.Principal, threadID string, previousRunId string) ([]ConversationMessage, error) {
	namespace := who.Namespace
	ctx, span := tracer.Start(ctx, "InMemoryConversationPersistence.LoadMessages")
	defer span.End()

	span.SetAttributes(
		attribute.String("namespace", namespace),
		attribute.String("thread_id", threadID),
		attribute.String("previous_run_id", previousRunId),
	)

	if threadID == "" {
		return []ConversationMessage{}, nil
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	// Get the thread
	thread, exists := p.threads[historyKey(namespace, threadID)]
	if !exists {
		return []ConversationMessage{}, nil
	}

	// Check if there's a summary for this thread
	summary, hasSummary := p.summaries[historyKey(namespace, threadID)]

	// Get the ordered messages for this thread
	messageIDs, exists := p.messagesByThread[historyKey(namespace, threadID)]
	if !exists {
		return []ConversationMessage{}, nil
	}

	var result []ConversationMessage

	// If we have a summary, check if it's applicable
	if hasSummary && summary.LastSummarizedRunID != "" {
		// Find the position of the last summarized message
		summarizedIdx := -1
		targetIdx := -1
		for i, runID := range messageIDs {
			if runID == summary.LastSummarizedRunID {
				summarizedIdx = i
			}
			if runID == previousRunId {
				targetIdx = i
			}
		}

		// If the summary covers messages before the target, use it
		if summarizedIdx >= 0 && summarizedIdx < targetIdx {
			// Add the summary as the first message
			summaryMsg := ConversationMessage{
				RunID:          summary.ID,
				ThreadID:       summary.ThreadID,
				ConversationID: thread.ConversationID,
				GroupID:        thread.GroupID,
				ParentThreadID: thread.ParentThreadID,
				Hidden:         thread.Hidden,
				Messages:       []Message{summary.SummaryMessage},
				Meta:           summary.Meta,
			}
			result = append(result, summaryMsg)

			// Add messages after the summarized point up to and including the target
			for i := summarizedIdx + 1; i <= targetIdx; i++ {
				m := p.messages[historyKey(namespace, messageIDs[i])]
				result = append(result, ConversationMessage{
					RunID:          m.RunID,
					ThreadID:       m.ThreadID,
					ConversationID: m.ConversationID,
					GroupID:        m.GroupID,
					ParentThreadID: m.ParentThreadID,
					Hidden:         m.Hidden,
					Messages:       m.Messages,
					Meta:           m.Meta,
				})
			}

			return result, nil
		}
	}

	// No applicable summary, return all messages up to and including previousRunID
	for _, runID := range messageIDs {
		m := p.messages[historyKey(namespace, runID)]
		result = append(result, ConversationMessage{
			RunID:          m.RunID,
			ThreadID:       m.ThreadID,
			ConversationID: m.ConversationID,
			GroupID:        m.GroupID,
			ParentThreadID: m.ParentThreadID,
			Hidden:         m.Hidden,
			Messages:       m.Messages,
			Meta:           m.Meta,
		})

		if runID == previousRunId {
			break
		}
	}

	span.SetAttributes(attribute.Int("conversation_messages_count", len(result)))

	return result, nil
}

// SaveMessages saves messages with support for conversations and threads
func (p *InMemoryConversationPersistence) SaveMessages(ctx context.Context, who principal.Principal, groupID, parentThreadID string, hidden bool, runId, previousRunId, threadId, conversationId string, messages []Message, meta map[string]any) error {
	namespace := who.Namespace
	ctx, span := tracer.Start(ctx, "InMemoryConversationPersistence.SaveMessages")
	defer span.End()

	span.SetAttributes(
		attribute.String("namespace", namespace),
		attribute.String("previous_run_id", previousRunId),
		attribute.String("thread_id", threadId),
		attribute.String("conversation_id", conversationId),
		attribute.Int("messages_count", len(messages)),
	)

	p.mu.Lock()
	defer p.mu.Unlock()

	groupID = NormalizeGroupID(groupID)
	// New threads within an existing conversation belong to that same group,
	// agent-started ones included: groups gather a routine's conversations,
	// and only the parent thread links a thread to the one that started it.
	// Parent and hidden describe the thread itself (a sub-agent thread shares
	// its caller's conversation but not its visibility), so new threads keep
	// the values supplied; continuations and forks keep their thread's.
	if conversationId != "" {
		for _, existing := range p.threads {
			if existing.Namespace == namespace && existing.ConversationID == conversationId {
				groupID = existing.GroupID
				break
			}
		}
	}
	if existing, ok := p.threads[historyKey(namespace, threadId)]; ok {
		groupID = existing.GroupID
		parentThreadID = existing.ParentThreadID
		hidden = existing.Hidden
	}
	// Only continuations and forks have a parent. Legacy files may contain a
	// row indexed under an empty run ID; it must not classify new conversations.
	if previousRunId != "" {
		if previous, ok := p.messages[historyKey(namespace, previousRunId)]; ok {
			groupID = previous.GroupID
			parentThreadID = previous.ParentThreadID
			hidden = previous.Hidden
		}
	}
	now := time.Now()

	// Incremental save of an already-saved run. A single run can be
	// saved more than once under the same run id — e.g. it pauses for a
	// tool/approval round and is later continued — and each save carries
	// only the messages added since the previous one. Append those to
	// the existing record instead of overwriting it (which would drop
	// the earlier messages, often the user turn that opened the run) and
	// don't re-index the run in its thread.
	if existing, ok := p.messages[historyKey(namespace, runId)]; ok {
		if threadId != "" && existing.ThreadID != threadId {
			// A fork is assigned a new thread on its first save. Its manager
			// still supplies the source thread and parent run on later saves.
			parent := p.messages[historyKey(namespace, previousRunId)]
			if parent == nil || parent.ThreadID != threadId || existing.PreviousRunID != previousRunId {
				return fmt.Errorf("run ID %q already belongs to another thread", runId)
			}
		}
		existing.Messages = append(existing.Messages, messages...)
		existing.UpdatedAt = now
		if meta != nil {
			existing.Meta = meta
		}
		if t := p.threads[historyKey(namespace, existing.ThreadID)]; t != nil {
			t.LastRunID = runId
		}
		return nil
	}

	var threadID string
	var convID string

	// Case 1: Starting a new conversation with a provided conversationId
	if previousRunId == "" {
		convID = conversationId
		if convID == "" {
			convID = uuid.NewString()
		}

		threadID = threadId
		if threadID == "" {
			threadID = uuid.NewString()
		}

		// Create a new thread
		p.threads[historyKey(namespace, threadID)] = &inMemoryThread{GroupID: groupID, ParentThreadID: parentThreadID, Hidden: hidden,
			ThreadID:       threadID,
			OriginRunID:    runId,
			ConversationID: convID,
			LastRunID:      runId,
			Namespace:      namespace,
			CreatedAt:      now,
		}
		p.messagesByThread[historyKey(namespace, threadID)] = []string{}
	} else if previousRunId != "" {
		// Case 2: Continuing an existing conversation
		prevMsg, exists := p.messages[historyKey(namespace, previousRunId)]
		if !exists {
			// Previous message doesn't exist, create a new thread
			convID = conversationId
			if convID == "" {
				convID = uuid.New().String()
			}
			threadID = uuid.New().String()

			p.threads[historyKey(namespace, threadID)] = &inMemoryThread{GroupID: groupID, ParentThreadID: parentThreadID, Hidden: hidden,
				ThreadID:       threadID,
				ConversationID: convID,
				OriginRunID:    runId,
				LastRunID:      runId,
				Namespace:      namespace,
				CreatedAt:      now,
			}
			p.messagesByThread[historyKey(namespace, threadID)] = []string{}
		} else {
			// Continue in the existing thread
			threadID = prevMsg.ThreadID
			convID = prevMsg.ConversationID

			thread := p.threads[historyKey(namespace, threadID)]
			if thread != nil {
				// Check if we're branching (previousRunId is not the last message)
				if thread.LastRunID != previousRunId {
					// Create a new thread (branch)
					newThreadID := uuid.New().String()
					threadID = newThreadID

					// Copy messages up to previousRunId to the new thread
					oldMessages := p.messagesByThread[historyKey(namespace, prevMsg.ThreadID)]
					newMessages := []string{}
					for _, oldMsgID := range oldMessages {
						newMessages = append(newMessages, oldMsgID)
						if oldMsgID == previousRunId {
							break
						}
					}

					p.threads[historyKey(namespace, newThreadID)] = &inMemoryThread{GroupID: groupID, ParentThreadID: parentThreadID, Hidden: hidden,
						ThreadID:       newThreadID,
						ConversationID: convID,
						OriginRunID:    prevMsg.ThreadID, // Reference to original thread
						LastRunID:      runId,
						Namespace:      namespace,
						CreatedAt:      now,
					}
					p.messagesByThread[historyKey(namespace, newThreadID)] = newMessages
				} else {
					// Update the last message ID
					thread.LastRunID = runId
				}
			}
		}
	} else {
		// Case 3: Starting a completely new conversation
		convID = uuid.New().String()
		threadID = uuid.New().String()

		p.threads[historyKey(namespace, threadID)] = &inMemoryThread{GroupID: groupID, ParentThreadID: parentThreadID, Hidden: hidden,
			ThreadID:       threadID,
			ConversationID: convID,
			OriginRunID:    runId,
			LastRunID:      runId,
			Namespace:      namespace,
			CreatedAt:      now,
		}
		p.messagesByThread[historyKey(namespace, threadID)] = []string{}
	}

	// Create and store the message
	p.messages[historyKey(namespace, runId)] = &inMemoryMessage{GroupID: groupID, ParentThreadID: parentThreadID, Hidden: hidden,
		RunID:          runId,
		PreviousRunID:  previousRunId,
		ThreadID:       threadID,
		ConversationID: convID,
		Namespace:      namespace,
		Messages:       messages,
		Meta:           meta,
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	// Add message to the thread's message list
	p.messagesByThread[historyKey(namespace, threadID)] = append(p.messagesByThread[historyKey(namespace, threadID)], runId)

	return nil
}

// SaveSummary saves a conversation summary for a thread
func (p *InMemoryConversationPersistence) SaveSummary(ctx context.Context, who principal.Principal, summary Summary) error {
	namespace := who.Namespace
	ctx, span := tracer.Start(ctx, "InMemoryConversationPersistence.SaveSummary")
	defer span.End()

	p.mu.Lock()
	defer p.mu.Unlock()

	p.summaries[historyKey(namespace, summary.ThreadID)] = &inMemorySummary{
		ID:                  summary.ID,
		ThreadID:            summary.ThreadID,
		Namespace:           namespace,
		SummaryMessage:      summary.SummaryMessage,
		LastSummarizedRunID: summary.LastSummarizedRunID,
		CreatedAt:           summary.CreatedAt,
		Meta:                summary.Meta,
	}

	return nil
}

// getMessage returns the stored message for an ID, or nil if absent
func (p *InMemoryConversationPersistence) getMessage(namespace, runID string) *inMemoryMessage {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.messages[historyKey(namespace, runID)]
}

// getThread returns the stored thread for an ID, or nil if absent
func (p *InMemoryConversationPersistence) getThread(namespace, threadID string) *inMemoryThread {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.threads[historyKey(namespace, threadID)]
}

// Clear removes all stored data (useful for testing)
func (p *InMemoryConversationPersistence) Clear() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.messages = make(map[string]*inMemoryMessage)
	p.threads = make(map[string]*inMemoryThread)
	p.summaries = make(map[string]*inMemorySummary)
	p.messagesByThread = make(map[string][]string)
}

// GetMessageCount returns the total number of messages (useful for testing)
func (p *InMemoryConversationPersistence) GetMessageCount() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.messages)
}

// GetThreadCount returns the total number of threads (useful for testing)
func (p *InMemoryConversationPersistence) GetThreadCount() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.threads)
}

// Length-prefixing the namespace prevents delimiter-containing IDs from colliding.
func historyKey(namespace, id string) string {
	return strconv.Itoa(len(namespace)) + ":" + namespace + id
}
