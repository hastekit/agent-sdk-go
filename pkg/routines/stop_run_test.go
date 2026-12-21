package routines

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
)

// stoppingExecutor runs an occurrence until StopRun stops it.
type stoppingExecutor struct {
	fakeExecutor
	started chan Run
	stops   chan Run
}

func (e *stoppingExecutor) Execute(ctx context.Context, _ Routine, run Run) error {
	e.started <- run
	select {
	case <-e.stops:
		return ErrStopped
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (e *stoppingExecutor) StopRun(_ context.Context, _ Routine, run Run) error {
	e.stops <- run
	return nil
}

func testStopRun(t *testing.T, makeScheduler func(*Service) Scheduler) {
	t.Helper()
	ctx := context.Background()
	executor := &stoppingExecutor{started: make(chan Run, 1), stops: make(chan Run, 1)}
	service := NewService(testStore(t), executor)
	routine, err := service.Create(ctx, principal.Principal{Namespace: "tenant"}, definition())
	if err != nil {
		t.Fatal(err)
	}
	scheduler := makeScheduler(service)
	handler := NewHTTPHandler(service, HTTPConfig{Scheduler: scheduler, PrincipalResolver: func(r *http.Request) (agents.Principal, error) {
		return agents.Principal{Namespace: "tenant"}, nil
	}})
	stopRequest := func() int {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/routines/"+routine.ID+"/stop", nil))
		return res.Code
	}
	stop := startScheduler(t, scheduler)
	defer stop()
	await(t, func() bool { _, err := scheduler.Status(ctx, routine.Principal, routine.ID); return err == nil })
	if code := stopRequest(); code != 409 {
		t.Fatalf("stop with nothing running: %d", code)
	}
	before := state(t, scheduler, routine)

	var queued Run
	await(t, func() bool { queued, err = scheduler.RunNow(ctx, routine.Principal, routine.ID); return err == nil })
	select {
	case <-executor.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the run never started")
	}
	await(t, func() bool { return state(t, scheduler, routine).Pending.Status == "running" })
	if code := stopRequest(); code != 202 {
		t.Fatalf("stop: %d", code)
	}
	await(t, func() bool { return completed(scheduler, routine) })
	after := state(t, scheduler, routine)
	if after.LastRun.ID != queued.ID || after.LastRun.Status != "stopped" || after.LastRun.Error != "" || after.LastRun.Attempts != 1 {
		t.Fatalf("stopped run recorded as %+v", after.LastRun)
	}
	if after.Pending != nil || after.Paused || !after.NextRunAt.Equal(before.NextRunAt) {
		t.Fatalf("stopping one run changed the schedule: %+v", after)
	}
	if _, err := scheduler.StopRun(ctx, routine.Principal, routine.ID); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("stop after the run ended: %v", err)
	}
}

func TestLocalStopRun(t *testing.T) {
	testStopRun(t, func(service *Service) Scheduler {
		return NewLocalScheduler(service, testStateStore(t), SchedulerConfig{PollInterval: time.Millisecond})
	})
}
func TestRedisStopRun(t *testing.T) {
	client, prefix := redisTestClient(t)
	testStopRun(t, func(service *Service) Scheduler {
		return NewRedisScheduler(service, client, RedisSchedulerConfig{Prefix: prefix, SchedulerConfig: SchedulerConfig{PollInterval: time.Millisecond}})
	})
}

// A scheduled occurrence that is stopped is not retried, and the routine
// keeps its schedule.
func TestStoppedOccurrenceIsNotRetried(t *testing.T) {
	now := time.Now().UTC()
	r := scheduledRoutine{Routine: Routine{Definition: definition(), Enabled: true},
		State: RoutineState{Pending: &Run{ID: "run", Attempts: 1, Status: "running"}}}
	got, err := finishAttempt(r, ErrStopped, now, SchedulerConfig{}.defaults())
	if err != nil {
		t.Fatal(err)
	}
	if got.State.Pending != nil || got.State.LastRun.Status != "stopped" || got.State.Paused || got.State.NextRunAt.IsZero() {
		t.Fatalf("%+v", got.State)
	}
}

// AgentExecutor runs an occurrence on its thread's stream, so StopRun reaches
// it, and reports the stop.
func TestAgentExecutorStopsTheOccurrence(t *testing.T) {
	broker := streambroker.NewMemoryStreamBroker()
	running := make(chan string, 1)
	agent := agents.NewAgent(&agents.AgentOptions{Name: "assistant", StreamBroker: broker, Runtime: runtimeFunc(func(ctx context.Context, _ *agents.Agent, in *agents.AgentInput) (*agents.AgentOutput, error) {
		running <- in.StreamID
		for {
			if stopped, _ := broker.IsStopped(ctx, in.StreamID); stopped {
				return &agents.AgentOutput{Status: agentstate.RunStatusCompleted}, nil
			}
			time.Sleep(time.Millisecond)
		}
	})})
	ex := &AgentExecutor{Registry: static(agent)}
	r := Routine{Definition: definition(), ID: "routine", Principal: principal.Principal{Namespace: "tenant"}}
	run := Run{ID: "occurrence", AgentRunID: "attempt"}
	done := make(chan error, 1)
	go func() { done <- ex.Execute(context.Background(), r, run) }()
	if stream := <-running; stream != agents.StreamIDForThread("tenant", "occurrence") {
		t.Fatalf("the run is not on its thread's stream: %s", stream)
	}
	if err := ex.StopRun(context.Background(), r, run); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrStopped) {
			t.Fatalf("a stopped run reported %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not stop")
	}
}
