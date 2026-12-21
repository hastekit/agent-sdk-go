package agents_test

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type claimBroker interface {
	agents.StreamBroker
	agents.RunClaimBroker
}

// atTheEnd calls ending once, as the first run is about to announce its end:
// after its last look at its queue, before anyone can tell it is over.
type atTheEnd struct {
	claimBroker
	once   sync.Once
	ending func()
}

func (b *atTheEnd) Publish(ctx context.Context, channel string, chunk *responses.ResponseChunk) error {
	if chunk.OfRunCompleted != nil {
		b.once.Do(b.ending)
	}
	return b.claimBroker.Publish(ctx, channel, chunk)
}

// A task that finishes just as a run ends is not left on the queue of that
// run: its result starts the next one.
func TestBackgroundTask_ResultArrivingAsARunEndsStartsTheNext(t *testing.T) {
	for name, newBroker := range map[string]func(t *testing.T) claimBroker{
		"memory": func(*testing.T) claimBroker { return streambroker.NewMemoryStreamBroker() },
		"redis": func(t *testing.T) claimBroker {
			addr := os.Getenv("HASTEKIT_REDIS_TEST_ADDR")
			if addr == "" {
				t.Skip("set HASTEKIT_REDIS_TEST_ADDR for Redis integration tests")
			}
			client := redis.NewClient(&redis.Options{Addr: addr})
			t.Cleanup(func() { _ = client.Close() })
			broker, err := streambroker.NewRedisStreamBroker(streambroker.RedisStreamBrokerOptions{Client: client, Prefix: "bg-test:" + uuid.NewString() + ":", ActiveTTL: time.Minute})
			require.NoError(t, err)
			return broker
		},
	} {
		t.Run(name, func(t *testing.T) {
			tool := newBackgroundTool("index", "task-1")
			broker := &atTheEnd{claimBroker: newBroker(t), ending: func() {
				close(tool.release)
				time.Sleep(200 * time.Millisecond) // the result is delivered meanwhile
			}}
			llm := &scriptedLLM{script: []*responses.Response{
				toolCallResponse("call_1", "index", "{}"), textResponse("indexing started"), textResponse("all done"),
			}}
			agent := agents.NewAgent(&agents.AgentOptions{Name: "main", Tools: []agents.Tool{tool}, StreamBroker: broker}).WithLLM(llm)

			runAgent(t, agent, &agents.AgentInput{Principal: agents.Principal{Namespace: "test"}, ThreadID: "thread-ending", Message: userMessage("index the docs")})
			agent.WaitForBackgroundTasks()

			require.Equal(t, 3, llm.callCount(), "the result started a run")
			require.Contains(t, messagesText(llm.request(2).Input.OfInputMessageList), "indexed 4210 documents")
		})
	}
}
