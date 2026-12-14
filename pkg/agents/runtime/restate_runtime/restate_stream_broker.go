package restate_runtime

import (
	"context"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	restate "github.com/restatedev/sdk-go"
)

// RestateStreamBroker is the workflow-side StreamBroker proxy. IsStopped,
// DrainMessages and WaitToolResult are wrapped in restate.Run so the broker
// reads the loop and its client tools make are durable across replays. The
// remaining methods are pass-through to the wrapped broker — they are
// either called from outside the workflow (Subscribe/Stop/Enqueue/IsActive),
// or their durability is owned by the corresponding proxy (e.g. the LLM
// proxy publishes from inside its own restate.Run). Heartbeats delegate directly
// without Restate calls, leaving renewal scheduling to the wrapped broker.
type RestateStreamBroker struct {
	restateCtx    restate.WorkflowContext
	wrappedBroker agents.StreamBroker
}

func NewRestateStreamBroker(restateCtx restate.WorkflowContext, wrappedBroker agents.StreamBroker) agents.StreamBroker {
	return &RestateStreamBroker{
		restateCtx:    restateCtx,
		wrappedBroker: wrappedBroker,
	}
}

var (
	_ agents.StreamBroker = (*RestateStreamBroker)(nil)
	_ agents.RunFeed      = (*RestateStreamBroker)(nil)
)

func (b *RestateStreamBroker) Publish(ctx context.Context, channel string, chunk *responses.ResponseChunk) error {
	return b.wrappedBroker.Publish(ctx, channel, chunk)
}

func (b *RestateStreamBroker) Subscribe(ctx context.Context, channel string) (<-chan *responses.ResponseChunk, error) {
	return b.wrappedBroker.Subscribe(ctx, channel)
}

func (b *RestateStreamBroker) Close(ctx context.Context, channel string) error {
	return b.wrappedBroker.Close(ctx, channel)
}

func (b *RestateStreamBroker) Stop(ctx context.Context, channel string) error {
	return b.wrappedBroker.Stop(ctx, channel)
}

func (b *RestateStreamBroker) EnqueueMessage(ctx context.Context, channel string, msg messages.Message) error {
	return b.wrappedBroker.EnqueueMessage(ctx, channel, msg)
}

func (b *RestateStreamBroker) JoinRun(ctx context.Context, channel string, msg messages.Message) (bool, error) {
	return b.wrappedBroker.JoinRun(ctx, channel, msg)
}

func (b *RestateStreamBroker) IsActive(ctx context.Context, channel string) (bool, error) {
	return b.wrappedBroker.IsActive(ctx, channel)
}

func (b *RestateStreamBroker) IsStopped(ctx context.Context, channel string) (bool, error) {
	return restate.Run(b.restateCtx, func(ctx restate.RunContext) (bool, error) {
		return b.wrappedBroker.IsStopped(ctx, channel)
	}, restate.WithName("IsStopped"))
}

// PublishRunEvent and ReadRunEvents forward the run feed to the real broker.
//
// They have to be here at all because a capability is only offered by the type
// that declares it. The loop reaches the feed by asking whether its broker is
// an agents.RunFeed, and a proxy that merely holds one that is would answer no.
func (b *RestateStreamBroker) PublishRunEvent(ctx context.Context, event agents.RunEvent) error {
	feed, ok := b.wrappedBroker.(agents.RunFeed)
	if !ok {
		return nil
	}
	return feed.PublishRunEvent(ctx, event)
}

func (b *RestateStreamBroker) ReadRunEvents(
	ctx context.Context,
	namespaces []string,
	cursor string,
	wait time.Duration,
) ([]agents.RunEvent, string, error) {
	feed, ok := b.wrappedBroker.(agents.RunFeed)
	if !ok {
		return nil, cursor, nil
	}
	return feed.ReadRunEvents(ctx, namespaces, cursor, wait)
}

func (b *RestateStreamBroker) DrainMessages(ctx context.Context, channel string) ([]messages.Message, error) {
	return restate.Run(b.restateCtx, func(ctx restate.RunContext) ([]messages.Message, error) {
		return b.wrappedBroker.DrainMessages(ctx, channel)
	}, restate.WithName("DrainMessages"))
}

func (b *RestateStreamBroker) DrainOrFinish(_ context.Context, channel string) ([]messages.Message, error) {
	return restate.Run(b.restateCtx, func(ctx restate.RunContext) ([]messages.Message, error) {
		return b.wrappedBroker.DrainOrFinish(ctx, channel)
	}, restate.WithName("DrainOrFinish"))
}

// toolResultWait carries WaitToolResult's outcome through the journal.
type toolResultWait struct {
	Result string `json:"result,omitempty"`
	Found  bool   `json:"found,omitempty"`
}

// WaitToolResult waits in a journaled step, so a replay reuses the recorded
// result. Configure the Restate invocation timeouts above the client tool timeout.
func (b *RestateStreamBroker) WaitToolResult(_ context.Context, channel, callID string, timeout time.Duration) (string, bool, error) {
	wait, err := restate.Run(b.restateCtx, func(ctx restate.RunContext) (toolResultWait, error) {
		result, found, err := b.wrappedBroker.WaitToolResult(ctx, channel, callID, timeout)
		return toolResultWait{Result: result, Found: found}, err
	}, restate.WithName("WaitToolResult"))
	return wait.Result, wait.Found, err
}

// StartHeartbeat delegates live invocation ownership without adding any Restate journal steps.
func (b *RestateStreamBroker) StartHeartbeat(ctx context.Context, channel string) func() {
	return b.wrappedBroker.StartHeartbeat(ctx, channel)
}
