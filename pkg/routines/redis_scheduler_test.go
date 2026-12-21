package routines

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/redis/go-redis/v9"
)

func redisTestClient(t *testing.T) (*redis.Client, string) {
	t.Helper()
	addr := os.Getenv("HASTEKIT_REDIS_TEST_ADDR")
	if addr == "" {
		t.Skip("set HASTEKIT_REDIS_TEST_ADDR for Redis integration tests")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	if err := client.Ping(context.Background()).Err(); err != nil {
		t.Fatal(err)
	}
	prefix := "{routines-test-" + uuid.NewString() + "}"
	t.Cleanup(func() {
		_ = client.Del(context.Background(), prefix+":owner", prefix+":state", prefix+":due", prefix+":queued").Err()
		_ = client.Close()
	})
	return client, prefix
}
func TestRedisPersistsSchedulerStateOnly(t *testing.T) {
	client, prefix := redisTestClient(t)
	store := testStore(t)
	r := due(t, store)
	before, _ := os.ReadFile(store.file.Name())
	var calls atomic.Int32
	ex := &fakeExecutor{execute: func(context.Context, Routine, Run) error { calls.Add(1); return nil }}
	svc := NewService(store, ex)
	config := RedisSchedulerConfig{SchedulerConfig: SchedulerConfig{PollInterval: 5 * time.Millisecond}, Prefix: prefix, LeaseDuration: time.Second}
	first := NewRedisScheduler(svc, client, config)
	stop := startScheduler(t, first)
	await(t, func() bool { return completed(first, r) })
	stop()
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	fresh := NewRedisScheduler(svc, client, config)
	stop = startScheduler(t, fresh)
	await(t, func() bool { return svc.running.Load() })
	time.Sleep(30 * time.Millisecond)
	stop()
	if calls.Load() != 1 || state(t, fresh, r).LastRun.Status != "succeeded" {
		t.Fatal("lost durable completion")
	}
	after, _ := os.ReadFile(store.file.Name())
	if string(before) != string(after) {
		t.Fatal("execution changed definition JSONL")
	}
	if n := client.ZCard(context.Background(), prefix+":due").Val(); n != 0 {
		t.Fatal("completed job still due", n)
	}
}
func TestRedisInterruptedRunRecoversAndFencesOldOwner(t *testing.T) {
	client, prefix := redisTestClient(t)
	store := testStore(t)
	r := due(t, store)
	started := make(chan Run, 1)
	ex := &fakeExecutor{execute: func(ctx context.Context, _ Routine, run Run) error { started <- run; <-ctx.Done(); return ctx.Err() }}
	svc := NewService(store, ex)
	config := RedisSchedulerConfig{SchedulerConfig: SchedulerConfig{PollInterval: 5 * time.Millisecond}, Prefix: prefix, LeaseDuration: 300 * time.Millisecond}
	first := NewRedisScheduler(svc, client, config)
	stop := startScheduler(t, first)
	run := <-started
	// Another process/service cannot take ownership of the same Redis scheduler.
	other := NewRedisScheduler(NewService(store, &fakeExecutor{}), client, config)
	if err := other.Run(context.Background()); !errors.Is(err, ErrSchedulerOwned) {
		t.Fatal(err)
	}
	stop()
	pending := state(t, first, r).Pending
	if pending == nil || pending.ID != run.ID {
		t.Fatal("lost interrupted occurrence")
	}
	recovered := make(chan Run, 1)
	fresh := NewRedisScheduler(NewService(store, &fakeExecutor{execute: func(_ context.Context, _ Routine, run Run) error { recovered <- run; return nil }}), client, config)
	stop = startScheduler(t, fresh)
	await(t, func() bool { return completed(fresh, r) })
	second := <-recovered
	if second.ID != run.ID || second.Attempts != 2 {
		t.Fatalf("%+v", second)
	}
	row, _ := newScheduled(r, time.Now())
	if err := first.backend.Save(context.Background(), key(r.Principal.Namespace, r.ID), row); !errors.Is(err, ErrSchedulerLeaseLost) {
		t.Fatal("stale owner wrote state", err)
	}
	stop()
}
func TestRedisLeaseLossCancelsExecution(t *testing.T) {
	client, prefix := redisTestClient(t)
	store := testStore(t)
	due(t, store)
	entered := make(chan struct{})
	cancelled := make(chan struct{})
	svc := NewService(store, &fakeExecutor{execute: func(ctx context.Context, _ Routine, _ Run) error {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		return ctx.Err()
	}})
	scheduler := NewRedisScheduler(svc, client, RedisSchedulerConfig{SchedulerConfig: SchedulerConfig{PollInterval: 5 * time.Millisecond}, Prefix: prefix, LeaseDuration: 150 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	<-entered
	if err := client.Set(context.Background(), prefix+":owner", "replacement", time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("lease loss did not cancel")
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrSchedulerLeaseLost) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("scheduler did not stop")
	}
	if owner := client.Get(context.Background(), prefix+":owner").Val(); owner != "replacement" {
		t.Fatal("old owner removed replacement lease")
	}
}

// A process that is not running the scheduler queues a manual run in Redis,
// and the one running it takes it up; queued before it starts too.
func TestRedisRunNowFromAnotherProcess(t *testing.T) {
	client, prefix := redisTestClient(t)
	ctx := context.Background()
	release := make(chan struct{})
	started := make(chan Run, 2)
	service := NewService(testStore(t), &fakeExecutor{execute: func(ctx context.Context, _ Routine, run Run) error {
		started <- run
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}})
	routine, err := service.Create(ctx, principal.Principal{Namespace: "tenant"}, definition())
	if err != nil {
		t.Fatal(err)
	}
	config := RedisSchedulerConfig{Prefix: prefix, SchedulerConfig: SchedulerConfig{PollInterval: time.Millisecond}}
	other := NewRedisScheduler(service, client, config)
	queued, err := other.RunNow(ctx, routine.Principal, routine.ID)
	if err != nil || !queued.Manual || queued.Status != "queued" {
		t.Fatalf("queue before the scheduler runs: %+v %v", queued, err)
	}

	owner := NewRedisScheduler(service, client, config)
	stop := startScheduler(t, owner)
	defer stop()
	select {
	case run := <-started:
		if run.ID != queued.ID || !run.Manual {
			t.Fatalf("dispatched %+v, queued %+v", run, queued)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the queued run was not taken up")
	}
	if _, err := other.RunNow(ctx, routine.Principal, routine.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second run while one is pending: %v", err)
	}
	release <- struct{}{}
	await(t, func() bool { return completed(owner, routine) })
	if last := state(t, owner, routine).LastRun; last.ID != queued.ID || last.Status != "succeeded" {
		t.Fatalf("%+v", last)
	}

	again, err := other.RunNow(ctx, routine.Principal, routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case run := <-started:
		if run.ID != again.ID {
			t.Fatalf("dispatched %+v, queued %+v", run, again)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a run queued while the scheduler runs was not taken up")
	}
	release <- struct{}{}
	await(t, func() bool { return state(t, owner, routine).LastRun.ID == again.ID })
	if n, _ := client.LLen(ctx, prefix+":queued").Result(); n != 0 {
		t.Fatalf("%d runs left queued", n)
	}
}
