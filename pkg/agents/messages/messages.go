package messages

import (
	"time"

	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// Message is a bundle of provider messages authored by a single sender.
// It is the unit that carries multi-participant attribution through the
// run state (queued messages), the broker queue, and persistence.
type Message struct {
	ID       string                        `json:"id" db:"id"`
	SenderID string                        `json:"sender_id" db:"sender_id"`
	Messages []responses.InputMessageUnion `json:"messages" db:"messages"`

	// BackgroundTaskID names the task whose result this bundle carries.
	//
	// It is what lets a run reconcile the tasks it is still waiting on. The
	// result arrives as an ordinary user turn — the call that started the task
	// was answered when the tool returned, and a provider will not take a
	// second output against it — so a run has no other way to know that the
	// turn it just picked up is a task landing rather than someone speaking.
	//
	// Nothing announces the arrival from here: that is published by the
	// delivery, which knows the call and the tool as well. This is only the
	// bookkeeping.
	BackgroundTaskID string `json:"background_task_id,omitempty" db:"background_task_id"`

	// ToolStateUpdates are the ToolState changes a background task's result
	// carries (see agents.BackgroundResult). They travel with the bundle only
	// as far as the run that takes it in, which applies them and keeps the
	// bundle without them. A bundle that names no task the thread is waiting
	// on has them dropped, so a turn from outside cannot write run state.
	ToolStateUpdates map[string]string `json:"tool_state_updates,omitempty" db:"-"`

	// CreatedAt is when the bundle was produced: for a model reply or a tool
	// result, when the call returned (stamped by TimestampMiddleware inside
	// the call's step); for anything else, when it joined its run, read from
	// the run's clock. Both are recorded by a durable runtime, so replay
	// repeats them. Zero on bundles stored before it existed.
	CreatedAt time.Time `json:"created_at,omitzero" db:"created_at"`

	// Generation names the model call that produced the bundle: set on model
	// replies and summaries, nil on everything else, including a reply a
	// middleware gave without calling a model.
	Generation *Generation `json:"generation,omitempty" db:"generation"`
}

// Generation is the model call behind a bundle.
type Generation struct {
	// Provider and Model are the ones that answered, after any routing or
	// fallback. Model is as the provider reported it where it did.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// ResponseID is the provider's id for the response.
	ResponseID string `json:"response_id,omitempty"`
	// Usage is what this one call cost.
	Usage *responses.Usage `json:"usage,omitempty"`
	// Routing is how a router chose the model, when one did.
	Routing *responses.Routing `json:"routing,omitempty"`
}

// GenerationOf is the model call behind resp, or nil when no model answered
// it, as when a middleware replies itself.
func GenerationOf(resp *responses.Response) *Generation {
	if resp == nil || (resp.Provider == "" && resp.Model == "" && resp.Routing == nil) {
		return nil
	}
	return &Generation{Provider: resp.Provider, Model: resp.Model, ResponseID: resp.ID, Usage: resp.Usage, Routing: resp.Routing}
}

// New builds a bundle under a fresh uuid.
func New(senderID string, messages []responses.InputMessageUnion) Message {
	return NewWithID(uuid.NewString(), senderID, messages)
}

// NewWithID builds a bundle under an id the caller has already minted. The
// agent loop uses it: it runs inside a workflow under the durable runtimes,
// where a uuid drawn on the spot differs on every replay, so the id comes from
// the runtime's own journaled source instead.
func NewWithID(id, senderID string, messages []responses.InputMessageUnion) Message {
	return Message{
		ID:       id,
		SenderID: senderID,
		Messages: messages,
	}
}
