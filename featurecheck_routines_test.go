//go:build featurecheck

package sdk

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/routines"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Stopping a routine's running occurrence stops its agent mid-tool; the run is
// recorded as stopped, not retried, and the routine keeps its schedule.
func TestFeatureCheck_LocalRoutineRunStops(t *testing.T) {
	ctx := context.Background()
	log := &fcLog{}
	started := make(chan struct{})
	broker := streambroker.NewMemoryStreamBroker()
	provider := testutil.NewScriptedProvider(testutil.Step{Tool: "slow"}, testutil.Step{Text: "done"})
	agent, err := NewAgent(&AgentConfig{Name: "fc-routine-agent", LLM: provider,
		History: history.NewConversationManager(history.NewInMemoryConversationPersistence()),
		Tools:   []Tool{fcBlocking(log, "slow", started, nil)}}, func(o *agents.AgentOptions) { o.StreamBroker = broker })
	require.NoError(t, err)
	registry := NewRegistry()
	require.NoError(t, registry.Register(agent))

	store, err := routines.OpenJSONLStore(filepath.Join(t.TempDir(), "routines.jsonl"))
	require.NoError(t, err)
	defer store.Close()
	states, err := routines.OpenJSONLStateStore(filepath.Join(t.TempDir(), "state.jsonl"))
	require.NoError(t, err)
	defer states.Close()
	service := NewRoutineService(registry, store)
	scheduler := routines.NewLocalScheduler(service, states, routines.SchedulerConfig{PollInterval: 10 * time.Millisecond})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(runCtx) }()
	defer func() { cancel(); <-done }()

	routine, err := service.Create(ctx, "fc-tenant", fcAda, routines.Definition{Name: "Daily scan", Agent: agent.Name,
		Instruction: "Run the scan", Schedule: routines.Schedule{Cron: "0 9 * * *", Timezone: "UTC"}})
	require.NoError(t, err)
	var run routines.Run
	require.Eventually(t, func() bool { run, err = scheduler.RunNow(ctx, routine.Namespace, routine.ID); return err == nil }, 10*time.Second, 10*time.Millisecond)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the routine's agent never reached its tool")
	}
	require.Eventually(t, func() bool {
		_, err = scheduler.StopRun(ctx, routine.Namespace, routine.ID)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)

	require.Eventually(t, func() bool {
		state, err := scheduler.Status(ctx, routine.Namespace, routine.ID)
		return err == nil && state.LastRun != nil
	}, 10*time.Second, 10*time.Millisecond)
	state, err := scheduler.Status(ctx, routine.Namespace, routine.ID)
	require.NoError(t, err)
	assert.Equal(t, run.ID, state.LastRun.ID)
	assert.Equal(t, "stopped", state.LastRun.Status)
	assert.Equal(t, 1, state.LastRun.Attempts)
	assert.False(t, state.Paused)
	assert.False(t, state.NextRunAt.IsZero(), "the routine keeps its schedule")
	slow := log.of("slow")
	require.Len(t, slow, 1)
	assert.True(t, slow[0].Cancelled, "the running tool was cancelled")
	assert.Len(t, provider.Seen(), 1, "no model call after the stop")
}
