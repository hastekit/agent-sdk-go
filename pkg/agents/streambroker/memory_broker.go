package streambroker

import (
	"context"
	"sync"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// MemoryStreamBroker is an in-memory implementation of StreamBroker.
// It's suitable for testing and local development, or when all components
// run in the same process.
//
// Note: This broker does not persist across restarts. For production
// deployments with separate processes, use RedisStreamBroker.
type MemoryStreamBroker struct {
	mu          sync.RWMutex
	subscribers map[string][]*memorySubscriber
	closed      map[string]bool
	stopped     map[string]bool
	stopChans   map[string]chan struct{}
	queues      map[string][]messages.Message
	live        map[string]bool

	// closing marks a live run that has read its queue for the last time (see
	// DrainOrFinish) or published its end. releases wakes turns waiting for it
	// to close.
	closing  map[string]bool
	releases map[string]chan struct{}

	// toolResults holds outputs clients sent for waiting client tools.
	toolResults toolResultStore

	// transcripts retains what was published per channel so a subscriber
	// arriving mid-run — or after it finished — sees the whole run rather
	// than the tail. RedisStreamBroker is rejoinable for the same reason;
	// this keeps the in-process broker behaving the same way.
	transcripts map[string][]*responses.ResponseChunk

	// runFeed is the per-namespace run log — see run_feed.go. It has a lock of
	// its own: a reader waits on it for as long as a client holds a long poll
	// open, and doing that under the broker's main lock would stop every run
	// in the process.
	runFeed *feedHub
}

// maxTranscript caps retained chunks per channel, mirroring the Redis
// broker's MAXLEN: a rejoiner wants the run, not unbounded history.
const maxTranscript = 50_000

// NewMemoryStreamBroker creates a new in-memory stream broker.
func NewMemoryStreamBroker() *MemoryStreamBroker {
	return &MemoryStreamBroker{
		subscribers: make(map[string][]*memorySubscriber),
		closed:      make(map[string]bool),
		stopped:     make(map[string]bool),
		stopChans:   make(map[string]chan struct{}),
		queues:      make(map[string][]messages.Message),
		live:        make(map[string]bool),
		closing:     make(map[string]bool),
		releases:    make(map[string]chan struct{}),
		transcripts: make(map[string][]*responses.ResponseChunk),
		runFeed:     newFeedHub(),
	}
}

// Publish sends a response chunk to all subscribers of the given channel.
func (b *MemoryStreamBroker) Publish(ctx context.Context, channel string, chunk *responses.ResponseChunk) error {
	b.mu.Lock()

	// Don't publish to closed channels
	if b.closed[channel] {
		b.mu.Unlock()
		return nil
	}

	// Marked before anyone can see the end, so a turn sent in answer to it
	// waits for the channel rather than joining a run that is finishing.
	if isRunEnd(chunk) {
		b.closing[channel] = true
	}

	transcript := b.transcripts[channel]
	if len(transcript) >= maxTranscript {
		transcript = transcript[1:]
	}
	b.transcripts[channel] = append(transcript, chunk)

	subscribers := append([]*memorySubscriber(nil), b.subscribers[channel]...)
	b.mu.Unlock()

	for _, sub := range subscribers {
		if err := sub.send(ctx, chunk); err != nil {
			return err
		}
	}

	return nil
}

// Subscribe returns a channel that receives response chunks for the given channel.
// The buffer size is 100 chunks to handle bursts.
func (b *MemoryStreamBroker) Subscribe(ctx context.Context, channel string) (<-chan *responses.ResponseChunk, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	transcript := b.transcripts[channel]

	// A finished run still replays: a client that reconnects after it ended
	// gets the transcript and then the close, rather than an empty stream.
	if b.closed[channel] {
		ch := make(chan *responses.ResponseChunk, len(transcript))
		for _, chunk := range transcript {
			ch <- chunk
		}
		close(ch)
		return ch, nil
	}

	// Buffered past the replay so publishing doesn't block immediately.
	ch := make(chan *responses.ResponseChunk, len(transcript)+100)
	for _, chunk := range transcript {
		ch <- chunk
	}
	sub := &memorySubscriber{ch: ch, done: make(chan struct{})}
	b.subscribers[channel] = append(b.subscribers[channel], sub)

	// Handle context cancellation
	go func() {
		select {
		case <-ctx.Done():
			b.unsubscribe(channel, sub)
		case <-sub.done:
		}
	}()

	return ch, nil
}

// unsubscribe removes a subscriber from a channel.
func (b *MemoryStreamBroker) unsubscribe(channel string, target *memorySubscriber) {
	b.mu.Lock()
	defer b.mu.Unlock()

	subscribers := b.subscribers[channel]
	for i, sub := range subscribers {
		if sub == target {
			// Remove subscriber
			b.subscribers[channel] = append(subscribers[:i], subscribers[i+1:]...)
			sub.close()
			break
		}
	}
}

// Close signals that no more chunks will be published to the channel.
// This closes all subscriber channels for the given channel.
func (b *MemoryStreamBroker) Close(ctx context.Context, channel string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	// Mark channel as closed and release the run claim so the next turn
	// for this channel starts a fresh run.
	b.closed[channel] = true
	delete(b.live, channel)
	delete(b.closing, channel)
	if released, ok := b.releases[channel]; ok {
		close(released)
		delete(b.releases, channel)
	}

	// Close all subscriber channels
	for _, sub := range b.subscribers[channel] {
		sub.close()
	}

	// Clear subscribers
	delete(b.subscribers, channel)

	return nil
}

// EnqueueOrStart implements RunClaimBroker: atomically join an in-flight
// run on channel, or claim + reset the channel for a fresh run.
func (b *MemoryStreamBroker) EnqueueOrStart(ctx context.Context, channel string, msgs []messages.Message) (bool, error) {
	started := false
	err := b.route(ctx, channel, func(finishing bool) bool {
		switch {
		case !b.live[channel]:
			b.claim(channel)
			started = true
		case finishing:
			return false
		default:
			b.enqueue(channel, msgs)
		}
		return true
	})
	return started, err
}

// JoinRun queues msg for the run on channel, if one is going that still reads
// its queue.
func (b *MemoryStreamBroker) JoinRun(ctx context.Context, channel string, msg messages.Message) (bool, error) {
	joined := false
	err := b.route(ctx, channel, func(finishing bool) bool {
		switch {
		case !b.active(channel):
		case finishing:
			return false
		default:
			b.enqueue(channel, []messages.Message{msg})
			joined = true
		}
		return true
	})
	return joined, err
}

// route calls decide, holding mu, until it has decided, and between calls waits
// for the run on channel to close. A run that does not within closingWait
// counts as not finishing.
func (b *MemoryStreamBroker) route(ctx context.Context, channel string, decide func(finishing bool) bool) error {
	deadline := time.Now().Add(closingWait)
	for {
		b.mu.Lock()
		if decide(b.closing[channel] && time.Now().Before(deadline)) {
			b.mu.Unlock()
			return nil
		}
		released, ok := b.releases[channel]
		if !ok {
			released = make(chan struct{})
			b.releases[channel] = released
		}
		b.mu.Unlock()

		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-released:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
		timer.Stop()
	}
}

// claim wins the channel and clears stale state so the fresh run's Subscribe /
// Publish aren't short-circuited by a prior run on the same channel. Callers hold mu.
func (b *MemoryStreamBroker) claim(channel string) {
	b.live[channel] = true
	delete(b.closing, channel)
	b.queues[channel] = taskResults(b.queues[channel])
	delete(b.closed, channel)
	delete(b.stopped, channel)
	delete(b.transcripts, channel)
	// Drop the previous run's closed stop signal.
	delete(b.stopChans, channel)
}

// Stop records a stop request for the given channel and closes its stop
// signal so watchers (see WatchStop) unblock immediately. Idempotent.
func (b *MemoryStreamBroker) Stop(ctx context.Context, channel string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped[channel] {
		return nil
	}
	// Before flipping the flag: stopSignal hands back an already-closed
	// channel once it is set.
	ch := b.stopSignal(channel)
	b.stopped[channel] = true
	close(ch)
	return nil
}

// WatchStop implements StopWatcher. Nothing to poll in-process: Stop
// closes the channel directly. The release func is a no-op.
func (b *MemoryStreamBroker) WatchStop(ctx context.Context, channel string) (<-chan struct{}, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stopSignal(channel), func() {}
}

// stopSignal returns the channel Stop closes, creating it on first use.
// One created after the stop was recorded starts out closed, so WatchStop
// and IsStopped never disagree. Callers must hold b.mu.
func (b *MemoryStreamBroker) stopSignal(channel string) chan struct{} {
	ch, ok := b.stopChans[channel]
	if !ok {
		ch = make(chan struct{})
		if b.stopped[channel] {
			close(ch)
		}
		b.stopChans[channel] = ch
	}
	return ch
}

// IsStopped reports whether Stop has been called for the channel.
func (b *MemoryStreamBroker) IsStopped(ctx context.Context, channel string) (bool, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.stopped[channel], nil
}

// EnqueueMessage appends a message onto the channel's pending queue.
// The message remains available until DrainMessages is called.
func (b *MemoryStreamBroker) EnqueueMessage(ctx context.Context, channel string, msg messages.Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.enqueue(channel, []messages.Message{msg})
	return nil
}

// enqueue keeps a turn's tool outputs for their calls and queues the rest.
// Callers hold mu.
func (b *MemoryStreamBroker) enqueue(channel string, msgs []messages.Message) {
	outputs, rest := splitToolOutputs(msgs)
	for _, out := range outputs {
		b.toolResults.deliver(toolResultKey(channel, out.callID), out.content)
	}
	b.queues[channel] = append(b.queues[channel], rest...)
}

// DrainMessages atomically returns and removes all queued messages
// for the channel.
func (b *MemoryStreamBroker) DrainMessages(ctx context.Context, channel string) ([]messages.Message, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	msgs := b.queues[channel]
	delete(b.queues, channel)
	return msgs, nil
}

// DrainOrFinish is DrainMessages, and marks the run finishing when nothing is
// queued.
func (b *MemoryStreamBroker) DrainOrFinish(ctx context.Context, channel string) ([]messages.Message, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	msgs := b.queues[channel]
	delete(b.queues, channel)
	if len(msgs) == 0 && !b.closed[channel] {
		b.closing[channel] = true
	}
	return msgs, nil
}

// IsActive reports whether the channel has a run in flight. The run claim
// is the primary signal: a run whose only subscriber navigated away is
// still running, and is exactly what a client wants to rejoin.
func (b *MemoryStreamBroker) IsActive(ctx context.Context, channel string) (bool, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.active(channel), nil
}

// active is IsActive for callers holding mu.
func (b *MemoryStreamBroker) active(channel string) bool {
	return !b.closed[channel] && (b.live[channel] || len(b.subscribers[channel]) > 0)
}

// Reset clears all subscribers and closed state.
// Useful for testing.
func (b *MemoryStreamBroker) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()

	// Close all existing subscriber channels
	for _, subs := range b.subscribers {
		for _, sub := range subs {
			sub.close()
		}
	}

	b.subscribers = make(map[string][]*memorySubscriber)
	b.closed = make(map[string]bool)
	b.stopped = make(map[string]bool)
	b.stopChans = make(map[string]chan struct{})
	b.queues = make(map[string][]messages.Message)
	b.live = make(map[string]bool)
	b.closing = make(map[string]bool)
	b.releases = make(map[string]chan struct{})
	b.transcripts = make(map[string][]*responses.ResponseChunk)
}

// Each subscriber owns its channel. Closing done first releases blocked sends;
// the write lock then ensures all sends have left before ch is closed.
type memorySubscriber struct {
	mu   sync.RWMutex
	once sync.Once
	ch   chan *responses.ResponseChunk
	done chan struct{}
}

func (s *memorySubscriber) send(ctx context.Context, chunk *responses.ResponseChunk) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	select {
	case <-s.done:
		return nil
	default:
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case s.ch <- chunk:
		return nil
	}
}

func (s *memorySubscriber) close() {
	s.once.Do(func() {
		close(s.done)
		s.mu.Lock()
		defer s.mu.Unlock()
		close(s.ch)
	})
}

// StartHeartbeat is a no-op because in-memory streams have no expiring retention keys.
func (*MemoryStreamBroker) StartHeartbeat(context.Context, string) func() {
	return func() {}
}
