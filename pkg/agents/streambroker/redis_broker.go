package streambroker

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/redis/go-redis/v9"
)

// RedisStreamBroker implements StreamBroker using Redis Streams.
// Each channel (typically a stream id) maps to one Redis Stream that
// persists every chunk emitted for it. Subscribers always receive the
// full transcript from the first event and then tail any remaining
// events until Close is called. This makes streams rejoinable: a
// client that drops mid-stream can reconnect to the same channel and
// receive the complete transcript.
//
// Redis Streams give us:
//   - Durable event log with MAXLEN cap to bound memory
//   - Multiple independent readers per channel (no coordination needed)
//   - TTL-based automatic cleanup after a stream terminates
type RedisStreamBroker struct {
	client                 *redis.Client
	heartbeatInterval      time.Duration
	slowOperationThreshold time.Duration
	prefix                 string

	// runFeed is this process's window of run lifecycle events, filled by the
	// pub/sub subscriptions below rather than by local publishes — so a run
	// that starts on another replica reaches the browsers watching here.
	runFeed *feedHub

	feedMu       sync.Mutex
	feedSubs     map[string]bool
	feedCtx      context.Context
	feedStop     context.CancelFunc
	activeTTL    time.Duration
	replayTTL    time.Duration
	maxLen       int64
	readCount    int64
	blockTime    time.Duration
	stopPollTime time.Duration
}

// RedisStreamBrokerOptions configures the Redis stream broker.
type RedisStreamBrokerOptions struct {
	// SlowOperationThreshold controls warning logs for Redis operations and subscriber backpressure.
	// Default 250ms. Blocking reads allow their intentional block time in addition to this threshold.
	SlowOperationThreshold time.Duration

	// Addr is the Redis server address (e.g., "localhost:6379").
	Addr string

	// Password is the Redis password (optional).
	Password string

	// DB is the Redis database number (default 0).
	DB int

	// Prefix is prepended to all channel names (default "uno:stream:").
	// This allows multiple applications to share the same Redis instance.
	Prefix string

	// Client is an existing Redis client to use instead of creating a new one.
	// If provided, Addr/Password/DB are ignored.
	Client *redis.Client

	// ActiveTTL is the expiry after the last successful heartbeat. Default 30 minutes.
	ActiveTTL time.Duration

	// HeartbeatInterval controls how often the broker renews active stream retention.
	// Default is the smaller of one minute and ActiveTTL / 3; must be less than ActiveTTL.
	HeartbeatInterval time.Duration

	// ReplayTTL is the rejoin window applied after Close. Default 10 minutes.
	ReplayTTL time.Duration

	// MaxLen caps the approximate number of entries retained per stream
	// (XADD MAXLEN ~). Default 50,000. This limits event count, not bytes.
	MaxLen int64

	// StopPollInterval is how often WatchStop re-reads the stop flag,
	// bounding how long a stop takes to interrupt a running tool.
	// Default 500ms, and only paid while a tool is executing.
	StopPollInterval time.Duration
}

const (
	defaultActiveTTL = 30 * time.Minute
	defaultReplayTTL = 10 * time.Minute
	defaultMaxLen    = int64(50_000)
	defaultReadCount = int64(500)
	defaultBlock     = 5 * time.Second
	defaultStopPoll  = 500 * time.Millisecond

	// streamEndType is the sentinel event type written by Close so
	// Subscribe loops can terminate without relying on a status key.
	streamEndType = "__stream_end"
)

// NewRedisStreamBroker creates a new Redis-backed stream broker.
func NewRedisStreamBroker(opts RedisStreamBrokerOptions) (*RedisStreamBroker, error) {
	var client *redis.Client

	if opts.Client != nil {
		client = opts.Client
	} else {
		client = redis.NewClient(&redis.Options{
			Addr:     opts.Addr,
			Password: opts.Password,
			DB:       opts.DB,
		})
	}

	// Test connection
	if err := client.Ping(context.Background()).Err(); err != nil {
		return nil, fmt.Errorf("failed to connect to Redis: %w", err)
	}

	prefix := opts.Prefix
	if prefix == "" {
		prefix = "uno:stream:"
	}

	activeTTL := opts.ActiveTTL
	if activeTTL <= 0 {
		activeTTL = defaultActiveTTL
	}
	replayTTL := opts.ReplayTTL
	if replayTTL <= 0 {
		replayTTL = defaultReplayTTL
	}
	maxLen := opts.MaxLen
	if maxLen <= 0 {
		maxLen = defaultMaxLen
	}
	stopPoll := opts.StopPollInterval
	if stopPoll <= 0 {
		stopPoll = defaultStopPoll
	}

	slowThreshold := opts.SlowOperationThreshold
	if slowThreshold <= 0 {
		slowThreshold = 250 * time.Millisecond
	}
	heartbeatInterval := opts.HeartbeatInterval
	if heartbeatInterval <= 0 {
		heartbeatInterval = min(time.Minute, activeTTL/3)
	}
	if heartbeatInterval <= 0 || heartbeatInterval >= activeTTL {
		return nil, fmt.Errorf("heartbeat interval must be positive and less than active TTL")
	}
	feedCtx, feedStop := context.WithCancel(context.Background())

	return &RedisStreamBroker{
		client:                 client,
		heartbeatInterval:      heartbeatInterval,
		slowOperationThreshold: slowThreshold,
		prefix:                 prefix,
		runFeed:                newFeedHub(),
		feedSubs:               map[string]bool{},
		feedCtx:                feedCtx,
		feedStop:               feedStop,
		activeTTL:              activeTTL,
		replayTTL:              replayTTL,
		maxLen:                 maxLen,
		readCount:              defaultReadCount,
		blockTime:              defaultBlock,
		stopPollTime:           stopPoll,
	}, nil
}

// streamKey returns the Redis Stream key for a channel.
func (b *RedisStreamBroker) streamKey(channel string) string {
	return b.prefix + channel
}

// stopKey returns the Redis key holding the stop flag for a channel.
func (b *RedisStreamBroker) stopKey(channel string) string {
	return b.prefix + "stop:" + channel
}

// queueKey returns the Redis list key holding queued input messages
// for a channel.
func (b *RedisStreamBroker) queueKey(channel string) string {
	return b.prefix + "queue:" + channel
}

// liveKey holds the run-claim flag for a channel — set while a run is in
// flight on a (deterministic) stream id and released by Close. Its TTL is
// a crash backstop and is refreshed by the agent heartbeat.
func (b *RedisStreamBroker) liveKey(channel string) string {
	return b.prefix + "live:" + channel
}

// closingKey marks a live run that has read its queue for the last time (see
// DrainOrFinish) or published its end. Set with the claim's TTL as a
// crash backstop; Close and the next claim clear it.
func (b *RedisStreamBroker) closingKey(channel string) string {
	return b.prefix + "closing:" + channel
}

// Publish appends a chunk and initializes expiry only when creating the stream.
func (b *RedisStreamBroker) Publish(ctx context.Context, channel string, chunk *responses.ResponseChunk) error {
	started := time.Now()
	data, err := sonic.Marshal(chunk)
	if err != nil {
		b.observe(ctx, "publish", channel, started, 0, err)
		return fmt.Errorf("failed to serialize chunk: %w", err)
	}

	// Marked before anyone can see the end, so a turn sent in answer to it
	// waits for the channel rather than joining a run that is finishing.
	if isRunEnd(chunk) {
		if err := b.client.Set(ctx, b.closingKey(channel), "1", b.activeTTL).Err(); err != nil {
			b.observe(ctx, "publish", channel, started, 0, err)
			return fmt.Errorf("failed to mark run closing: %w", err)
		}
	}

	// Atomic initialization avoids a crash leaving the first chunk without an expiry.
	err = appendStream.Run(ctx, b.client, []string{b.streamKey(channel)},
		b.activeTTL.Milliseconds(), b.maxLen, chunk.ChunkType(), data).Err()
	b.observe(ctx, "publish", channel, started, 0, err)
	if err != nil {
		return fmt.Errorf("failed to publish chunk: %w", err)
	}
	return nil
}

// PoolStats exposes cumulative connection pressure to application metrics collectors.
func (b *RedisStreamBroker) PoolStats() *redis.PoolStats { return b.client.PoolStats() }

// Log latency and pool pressure without logging prompts, tokens, or Redis credentials.
func (b *RedisStreamBroker) observe(ctx context.Context, operation, channel string, started time.Time, expectedWait time.Duration, err error) {
	if ctx.Err() != nil {
		return
	}
	elapsed := time.Since(started)
	if err == redis.Nil {
		err = nil
	}
	if err == nil && elapsed <= expectedWait+b.slowOperationThreshold {
		return
	}
	stats := b.PoolStats()
	attrs := []any{"operation", operation, "stream_id", channel, "duration", elapsed,
		"expected_wait", expectedWait, "pool_total_conns", stats.TotalConns,
		"pool_idle_conns", stats.IdleConns, "pool_timeouts", stats.Timeouts,
		"pool_wait_count", stats.WaitCount, "pool_wait_duration", time.Duration(stats.WaitDurationNs)}
	if err != nil {
		attrs = append(attrs, "error", err)
		slog.ErrorContext(ctx, "redis stream operation failed", attrs...)
		return
	}
	slog.WarnContext(ctx, "redis stream operation slow", attrs...)
}

// Retry failed reads without dropping the subscriber or losing its last delivered cursor.
func waitForRedisReadRetry(ctx context.Context) bool {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// Measure downstream backpressure separately from Redis read latency.
func (b *RedisStreamBroker) deliver(ctx context.Context, channel string, out chan<- *responses.ResponseChunk, chunk *responses.ResponseChunk) bool {
	started := time.Now()
	select {
	case out <- chunk:
		b.observe(ctx, "subscriber_delivery", channel, started, 0, nil)
		return true
	case <-ctx.Done():
		return false
	}
}

// Subscribe returns a channel that delivers every chunk of `channel`
// from the first event onward. It first drains the existing stream via
// XRANGE and then tails live entries with XREAD BLOCK. The output
// channel closes when Close has been called (the __stream_end sentinel
// is seen) or the context is cancelled.
//
// Multiple subscribers may be active for the same channel concurrently;
// each receives the full transcript independently.
func (b *RedisStreamBroker) Subscribe(ctx context.Context, channel string) (<-chan *responses.ResponseChunk, error) {
	out := make(chan *responses.ResponseChunk, 100)

	go func() {
		defer close(out)

		key := b.streamKey(channel)

		// Phase 1 — replay everything currently in the stream using
		// paginated XRANGE. lastID tracks the id of the last entry we
		// emitted so Phase 2's XREAD picks up from the right place.
		lastID := "0"
		cursor := "-"
		for {
			started := time.Now()
			entries, err := b.client.XRangeN(ctx, key, cursor, "+", b.readCount).Result()
			b.observe(ctx, "replay_read", channel, started, 0, err)
			if err != nil {
				if !waitForRedisReadRetry(ctx) {
					return
				}
				continue
			}
			if len(entries) == 0 {
				break
			}
			endSeen := false
			for _, entry := range entries {
				lastID = entry.ID
				chunk, isEnd, ok := decodeEntry(entry)
				if isEnd {
					endSeen = true
					break
				}
				if !ok {
					continue
				}
				if !b.deliver(ctx, channel, out, chunk) {
					return
				}
			}
			if endSeen {
				return
			}
			// XRANGE's start is inclusive, so bump past the last id.
			cursor = incrementID(lastID)
		}

		// Phase 2 — live tail. XREAD is exclusive of the passed id.
		for {
			if ctx.Err() != nil {
				return
			}
			started := time.Now()
			res, err := b.client.XRead(ctx, &redis.XReadArgs{
				Streams: []string{key, lastID},
				Count:   b.readCount,
				Block:   b.blockTime,
			}).Result()
			b.observe(ctx, "live_read", channel, started, b.blockTime, err)
			if err == redis.Nil {
				continue
			}
			if err != nil {
				if !waitForRedisReadRetry(ctx) {
					return
				}
				continue
			}
			for _, stream := range res {
				for _, entry := range stream.Messages {
					lastID = entry.ID
					chunk, isEnd, ok := decodeEntry(entry)
					if isEnd {
						return
					}
					if !ok {
						continue
					}
					if !b.deliver(ctx, channel, out, chunk) {
						return
					}
				}
			}
		}
	}()

	return out, nil
}

// Close writes a stream-end sentinel so active subscribers terminate
// their XREAD BLOCK loops, then shortens the stream's TTL to the
// replay window. Idempotent.
func (b *RedisStreamBroker) Close(ctx context.Context, channel string) error {
	started := time.Now()
	key := b.streamKey(channel)

	// Publish the sentinel, set replay retention, and release the claim atomically with heartbeats.
	_, err := b.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.XAdd(ctx, &redis.XAddArgs{Stream: key, MaxLen: b.maxLen, Approx: true,
			Values: map[string]any{"type": streamEndType, "payload": "{}"}})
		pipe.PExpire(ctx, key, b.replayTTL)
		pipe.Del(ctx, b.liveKey(channel), b.closingKey(channel))
		return nil
	})
	b.observe(ctx, "close", channel, started, 0, err)
	if err != nil {
		return fmt.Errorf("failed to close stream: %w", err)
	}
	return nil
}

// Stop records a stop request for the channel by setting a flag key
// with the active TTL. The agent loop polls this via IsStopped.
func (b *RedisStreamBroker) Stop(ctx context.Context, channel string) error {
	if err := b.client.Set(ctx, b.stopKey(channel), "1", b.activeTTL).Err(); err != nil {
		return fmt.Errorf("failed to set stop flag: %w", err)
	}
	return nil
}

// IsStopped reports whether Stop has been called for the channel.
func (b *RedisStreamBroker) IsStopped(ctx context.Context, channel string) (bool, error) {
	n, err := b.client.Exists(ctx, b.stopKey(channel)).Result()
	if err != nil {
		return false, fmt.Errorf("failed to read stop flag: %w", err)
	}
	return n > 0, nil
}

// WatchStop implements StopWatcher. The flag is usually set by another
// process, so polling is the only way to learn of it promptly — and only
// for the lifetime of the watch, i.e. while a tool call is in flight.
// Transient Redis errors are ignored so a blip doesn't drop the watch.
func (b *RedisStreamBroker) WatchStop(ctx context.Context, channel string) (<-chan struct{}, func()) {
	out := make(chan struct{})
	watchCtx, cancel := context.WithCancel(ctx)

	go func() {
		ticker := time.NewTicker(b.stopPollTime)
		defer ticker.Stop()

		for {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
				stopped, err := b.IsStopped(watchCtx, channel)
				if err != nil || !stopped {
					continue
				}
				close(out)
				return
			}
		}
	}()

	return out, cancel
}

// enqueueOrClaim decides a turn's route in one step, so it cannot race the
// run's end: it claims an idle channel (1), reports a finishing run (2), or
// joins the live run (0) — tool outputs to their calls' result keys, first
// output wins, and the rest to the run's queue. A claim clears what the
// previous run left, but for the background task results on its queue.
//
// KEYS: live, closing, queue, stream, stop, then one result key per output.
// ARGV: claim TTL ms, result TTL ms, queued count, the queued messages, then
// per output its value and notify channel, then whether to join even a
// finishing run ("1").
var enqueueOrClaim = redis.NewScript(`
local queued = tonumber(ARGV[3])
local outputs = #KEYS - 5
local force = ARGV[4 + queued + 2 * outputs] == "1"
if redis.call("EXISTS", KEYS[1]) == 0 then
  redis.call("SET", KEYS[1], "1", "PX", ARGV[1])
  local left = redis.call("LRANGE", KEYS[3], 0, -1)
  redis.call("DEL", KEYS[2], KEYS[3], KEYS[4], KEYS[5])
  for _, data in ipairs(left) do
    local ok, message = pcall(cjson.decode, data)
    if ok and type(message.background_task_id) == "string" and message.background_task_id ~= "" then
      redis.call("RPUSH", KEYS[3], data)
      redis.call("PEXPIRE", KEYS[3], ARGV[1])
    end
  end
  return 1
end
if not force and redis.call("EXISTS", KEYS[2]) == 1 then
  return 2
end
for i = 1, queued do
  redis.call("RPUSH", KEYS[3], ARGV[3 + i])
end
if queued > 0 then
  redis.call("PEXPIRE", KEYS[3], ARGV[1])
end
for i = 1, outputs do
  local value = ARGV[3 + queued + 2 * i - 1]
  if redis.call("SET", KEYS[5 + i], value, "NX", "PX", ARGV[2]) then
    redis.call("PUBLISH", ARGV[3 + queued + 2 * i], "1")
  end
end
return 0
`)

// closingPoll is how often a turn waiting on a finishing run checks for its release.
const closingPoll = 50 * time.Millisecond

// EnqueueOrStart implements RunClaimBroker. The claim is an atomic SETNX
// on liveKey: the winner resets the reused channel and starts a fresh run;
// everyone else joins the run in flight. A run that is finishing is waited out,
// so a turn it would never read starts the next run.
func (b *RedisStreamBroker) EnqueueOrStart(ctx context.Context, channel string, msgs []messages.Message) (bool, error) {
	outputs, rest := splitToolOutputs(msgs)
	keys := []string{b.liveKey(channel), b.closingKey(channel), b.queueKey(channel), b.streamKey(channel), b.stopKey(channel)}
	// The claim path ignores these; a fresh run takes msgs as its input.
	args := []any{b.activeTTL.Milliseconds(), toolResultTTL.Milliseconds(), len(rest)}
	for _, m := range rest {
		data, err := sonic.Marshal(m)
		if err != nil {
			return false, fmt.Errorf("failed to serialize message: %w", err)
		}
		args = append(args, data)
	}
	for _, out := range outputs {
		keys = append(keys, b.toolResultKey(channel, out.callID))
		args = append(args, out.content, b.toolResultNotifyChannel(channel, out.callID))
	}

	route, err := b.routeTurn(ctx, enqueueOrClaim, keys, args)
	if err != nil {
		return false, fmt.Errorf("failed to route turn: %w", err)
	}
	return route == 1, nil
}

// joinRun queues a message for the run on a channel (1), or reports a finishing
// run (2) or none (0). What is going is what IsActive says: a run need not have
// claimed its channel.
//
// KEYS: stream, closing, queue.
// ARGV: queue TTL ms, the stream-end type, the message, then whether to join
// even a finishing run ("1").
var joinRun = redis.NewScript(`
local last = redis.call("XREVRANGE", KEYS[1], "+", "-", "COUNT", 1)
if #last == 0 then
  return 0
end
local fields = last[1][2]
for i = 1, #fields, 2 do
  if fields[i] == "type" and fields[i + 1] == ARGV[2] then
    return 0
  end
end
if ARGV[4] ~= "1" and redis.call("EXISTS", KEYS[2]) == 1 then
  return 2
end
redis.call("RPUSH", KEYS[3], ARGV[3])
redis.call("PEXPIRE", KEYS[3], ARGV[1])
return 1
`)

// JoinRun queues msg for the run on channel, if one is going that still reads
// its queue.
func (b *RedisStreamBroker) JoinRun(ctx context.Context, channel string, msg messages.Message) (bool, error) {
	data, err := sonic.Marshal(msg)
	if err != nil {
		return false, fmt.Errorf("failed to serialize message: %w", err)
	}
	route, err := b.routeTurn(ctx, joinRun, []string{b.streamKey(channel), b.closingKey(channel), b.queueKey(channel)},
		[]any{b.activeTTL.Milliseconds(), streamEndType, data})
	if err != nil {
		return false, fmt.Errorf("failed to join run: %w", err)
	}
	return route == 1, nil
}

// routeTurn runs a routing script, whose last argument is whether to join even
// a finishing run, until it answers anything but that one is finishing (2). A
// run that has not closed within closingWait is joined.
func (b *RedisStreamBroker) routeTurn(ctx context.Context, script *redis.Script, keys []string, args []any) (int, error) {
	deadline := time.Now().Add(closingWait)
	for {
		force := "0"
		if !time.Now().Before(deadline) {
			force = "1"
		}
		route, err := script.Run(ctx, b.client, keys, append(args[:len(args):len(args)], force)...).Int()
		if err != nil || route != 2 {
			return route, err
		}
		timer := time.NewTimer(closingPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, ctx.Err()
		case <-timer.C:
		}
	}
}

// EnqueueMessage appends a JSON-encoded message to the channel's queue
// list. The list TTL is refreshed on each push.
func (b *RedisStreamBroker) EnqueueMessage(ctx context.Context, channel string, msg messages.Message) error {
	outputs, rest := splitToolOutputs([]messages.Message{msg})
	for _, out := range outputs {
		stored, err := b.client.SetNX(ctx, b.toolResultKey(channel, out.callID), out.content, toolResultTTL).Result()
		if err != nil {
			return fmt.Errorf("failed to store tool output: %w", err)
		}
		// The output is stored, so a missed notification only delays the waiter's next check.
		if stored {
			_ = b.client.Publish(ctx, b.toolResultNotifyChannel(channel, out.callID), "1").Err()
		}
	}
	if len(rest) == 0 {
		return nil
	}
	data, err := sonic.Marshal(rest[0])
	if err != nil {
		return fmt.Errorf("failed to serialize message: %w", err)
	}
	key := b.queueKey(channel)
	pipe := b.client.TxPipeline()
	pipe.RPush(ctx, key, data)
	pipe.Expire(ctx, key, b.activeTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("failed to enqueue message: %w", err)
	}
	return nil
}

// DrainMessages atomically returns and clears all queued messages.
// LRANGE+DEL inside MULTI/EXEC ensures concurrent drains never see
// partial state.
func (b *RedisStreamBroker) DrainMessages(ctx context.Context, channel string) ([]messages.Message, error) {
	key := b.queueKey(channel)
	pipe := b.client.TxPipeline()
	rangeCmd := pipe.LRange(ctx, key, 0, -1)
	pipe.Del(ctx, key)
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, fmt.Errorf("failed to drain messages: %w", err)
	}

	raw, err := rangeCmd.Result()
	if err != nil {
		return nil, fmt.Errorf("failed to read drained messages: %w", err)
	}
	return decodeQueued(raw), nil
}

// drainOrFinish empties a queue, or marks its run finishing when it is empty.
//
// KEYS: queue, closing. ARGV: closing TTL ms.
var drainOrFinish = redis.NewScript(`
local queued = redis.call("LRANGE", KEYS[1], 0, -1)
if #queued == 0 then
  redis.call("SET", KEYS[2], "1", "PX", ARGV[1])
else
  redis.call("DEL", KEYS[1])
end
return queued
`)

// DrainOrFinish is DrainMessages, and marks the run finishing when nothing is
// queued.
func (b *RedisStreamBroker) DrainOrFinish(ctx context.Context, channel string) ([]messages.Message, error) {
	raw, err := drainOrFinish.Run(ctx, b.client, []string{b.queueKey(channel), b.closingKey(channel)}, b.activeTTL.Milliseconds()).StringSlice()
	if err != nil {
		return nil, fmt.Errorf("failed to drain messages: %w", err)
	}
	return decodeQueued(raw), nil
}

func decodeQueued(raw []string) []messages.Message {
	out := make([]messages.Message, 0, len(raw))
	for _, s := range raw {
		var msg messages.Message
		if err := sonic.Unmarshal([]byte(s), &msg); err != nil {
			// Skip malformed entries rather than failing the whole drain.
			continue
		}
		out = append(out, msg)
	}
	return out
}

// IsActive reports whether the channel has an in-flight run. The
// stream key existing isn't sufficient — Close shrinks its TTL but
// the key lingers in the replay window. We additionally check whether
// the stream-end sentinel has been written.
func (b *RedisStreamBroker) IsActive(ctx context.Context, channel string) (bool, error) {
	key := b.streamKey(channel)
	n, err := b.client.Exists(ctx, key).Result()
	if err != nil {
		return false, fmt.Errorf("failed to check stream existence: %w", err)
	}
	if n == 0 {
		return false, nil
	}

	// Latest entry — if it's the stream-end sentinel, the run terminated.
	entries, err := b.client.XRevRangeN(ctx, key, "+", "-", 1).Result()
	if err != nil {
		return false, fmt.Errorf("failed to read latest entry: %w", err)
	}
	if len(entries) == 0 {
		// Key exists but no entries — treat as not active.
		return false, nil
	}
	if t, _ := entries[0].Values["type"].(string); t == streamEndType {
		return false, nil
	}
	return true, nil
}

// GetClient returns the underlying Redis client.
func (b *RedisStreamBroker) GetClient() *redis.Client {
	return b.client
}

// decodeEntry parses a Redis stream entry into a ResponseChunk. The
// second return is true when the entry is the stream-end sentinel. The
// third return is false when the entry's payload is malformed.
func decodeEntry(entry redis.XMessage) (*responses.ResponseChunk, bool, bool) {
	evType, _ := entry.Values["type"].(string)
	if evType == streamEndType {
		return nil, true, false
	}
	payload, _ := entry.Values["payload"].(string)
	var chunk responses.ResponseChunk
	if err := sonic.Unmarshal([]byte(payload), &chunk); err != nil {
		return nil, false, false
	}
	return &chunk, false, true
}

// incrementID returns the smallest Redis stream id strictly greater
// than id. Redis ids are "<ms>-<seq>"; incrementing the seq suffices.
func incrementID(id string) string {
	for i := len(id) - 1; i >= 0; i-- {
		if id[i] == '-' {
			seq, err := strconv.ParseUint(id[i+1:], 10, 64)
			if err != nil {
				return id
			}
			return id[:i+1] + strconv.FormatUint(seq+1, 10)
		}
	}
	return id
}
