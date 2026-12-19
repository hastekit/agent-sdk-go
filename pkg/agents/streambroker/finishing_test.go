package streambroker

import (
	"context"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

type finishingBroker interface {
	turnRouter
	DrainOrFinish(ctx context.Context, channel string) ([]messages.Message, error)
	JoinRun(ctx context.Context, channel string, msg messages.Message) (bool, error)
	Subscribe(ctx context.Context, channel string) (<-chan *responses.ResponseChunk, error)
}

func eachFinishingBroker(t *testing.T, test func(t *testing.T, broker finishingBroker)) {
	for name, newBroker := range routers(t) {
		t.Run(name, func(t *testing.T) { test(t, newBroker(t).(finishingBroker)) })
	}
}

func taskResult(taskID string) messages.Message {
	result := userTurn("done")
	result.BackgroundTaskID = taskID
	return result
}

var anyChunk = &responses.ResponseChunk{OfRunInProgress: &responses.ChunkRun[constants.ChunkTypeRunInProgress]{}}

// A run takes what reaches its queue until it looks once and finds nothing.
// From then on nothing is queued on it: a message waits for it to close, and
// then belongs to the next run.
func TestNothingJoinsARunThatIsFinishing(t *testing.T) {
	eachFinishingBroker(t, func(t *testing.T, broker finishingBroker) {
		ctx := t.Context()
		joined, err := broker.JoinRun(ctx, "thread", taskResult("task-0"))
		require.NoError(t, err)
		require.False(t, joined, "no run is going")

		started, err := broker.EnqueueOrStart(ctx, "thread", []messages.Message{userTurn("hello")})
		require.NoError(t, err)
		require.True(t, started)
		_, err = broker.Subscribe(ctx, "thread")
		require.NoError(t, err)
		require.NoError(t, broker.Publish(ctx, "thread", anyChunk))

		joined, err = broker.JoinRun(ctx, "thread", taskResult("task-1"))
		require.NoError(t, err)
		require.True(t, joined)
		queued, err := broker.DrainOrFinish(ctx, "thread")
		require.NoError(t, err)
		require.Len(t, queued, 1, "the run goes on with what it found")
		require.Equal(t, "task-1", queued[0].BackgroundTaskID)
		joined, err = broker.JoinRun(ctx, "thread", taskResult("task-2"))
		require.NoError(t, err)
		require.True(t, joined, "so it can still be joined")
		_, err = broker.DrainOrFinish(ctx, "thread")
		require.NoError(t, err)

		queued, err = broker.DrainOrFinish(ctx, "thread")
		require.NoError(t, err)
		require.Empty(t, queued)
		type answer struct {
			yes bool
			err error
		}
		join, start := make(chan answer, 1), make(chan answer, 1)
		go func() {
			joined, err := broker.JoinRun(ctx, "thread", taskResult("task-3"))
			join <- answer{joined, err}
			started, err := broker.EnqueueOrStart(ctx, "thread", []messages.Message{taskResult("task-3")})
			start <- answer{started, err}
		}()
		select {
		case <-join:
			t.Fatal("a message did not wait for the finishing run")
		case <-time.After(150 * time.Millisecond):
		}
		require.NoError(t, broker.Close(ctx, "thread"))
		require.Equal(t, answer{}, <-join)
		require.Equal(t, answer{yes: true}, <-start)
	})
}

// A run started without a claim is joined as a claimed one is.
func TestARunThatNeverClaimedItsChannelIsJoined(t *testing.T) {
	eachFinishingBroker(t, func(t *testing.T, broker finishingBroker) {
		ctx := t.Context()
		_, err := broker.Subscribe(ctx, "thread")
		require.NoError(t, err)
		require.NoError(t, broker.Publish(ctx, "thread", anyChunk))
		joined, err := broker.JoinRun(ctx, "thread", taskResult("task-1"))
		require.NoError(t, err)
		require.True(t, joined)
		queued, err := broker.DrainMessages(ctx, "thread")
		require.NoError(t, err)
		require.Len(t, queued, 1)
	})
}

// A run that failed or was stopped may leave its queue unread. The next one is
// given the task results on it, which nothing would deliver again, and not the
// rest.
func TestTheNextRunIsGivenTheTaskResultsLeftQueued(t *testing.T) {
	eachFinishingBroker(t, func(t *testing.T, broker finishingBroker) {
		ctx := t.Context()
		for turn := range 2 {
			started, err := broker.EnqueueOrStart(ctx, "thread", []messages.Message{userTurn("hello")})
			require.NoError(t, err)
			require.True(t, started)
			if turn == 0 {
				started, err = broker.EnqueueOrStart(ctx, "thread", []messages.Message{userTurn("and hurry"), taskResult("task-1")})
				require.NoError(t, err)
				require.False(t, started)
				require.NoError(t, broker.Close(ctx, "thread"))
			}
		}
		queued, err := broker.DrainMessages(ctx, "thread")
		require.NoError(t, err)
		require.Len(t, queued, 1)
		require.Equal(t, "task-1", queued[0].BackgroundTaskID)
	})
}
