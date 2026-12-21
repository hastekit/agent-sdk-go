package agents

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/logattrs"
)

// withRunLog has every record logged with ctx say which run it belongs to.
// The namespace is left out: it can name the user.
func withRunLog(ctx context.Context, agentName, runID string, in *AgentInput) context.Context {
	attrs := []slog.Attr{
		slog.String("run_id", runID),
		slog.String("agent", agentName),
		slog.String("thread_id", in.ThreadID),
		slog.String("conversation_id", in.ConversationID),
	}
	if group := history.NormalizeGroupID(in.GroupID); group != history.DefaultGroupID {
		attrs = append(attrs, slog.String("group_id", group))
	}
	if in.ParentThreadID != "" {
		attrs = append(attrs, slog.String("parent_thread_id", in.ParentThreadID))
	}
	return logattrs.With(ctx, attrs...)
}

// logRunEnd says how the run ended, what it used and how long it took.
func logRunEnd(ctx context.Context, output *AgentOutput, err error, usage responses.Usage, took time.Duration) {
	status := agentstate.RunStatusError
	if output != nil && output.Status != "" {
		status = output.Status
	}
	attrs := []slog.Attr{
		slog.String("status", string(status)),
		slog.Int64("duration_ms", took.Milliseconds()),
		slog.Int("input_tokens", usage.InputTokens),
		slog.Int("cached_tokens", usage.InputTokensDetails.CachedTokens),
		slog.Int("cache_write_tokens", usage.InputTokensDetails.CacheWriteTokens),
		slog.Int("output_tokens", usage.OutputTokens),
	}
	level := slog.LevelInfo
	if err != nil {
		level = slog.LevelError
		attrs = append(attrs, slog.Any("error", err))
	}
	slog.LogAttrs(ctx, level, "agent run finished", attrs...)
}

// logModelCall says what a model call was for, what it used and how long it
// took.
func logModelCall(ctx context.Context, call *ModelCall, request *responses.Request, response *responses.Response, err error, took time.Duration) {
	// The gateway picks the model after this, so the reply often names it
	// when the call does not.
	model := call.Model
	if model == "" && request != nil {
		model = request.Model
	}
	if model == "" && response != nil {
		model = response.Model
	}
	attrs := []slog.Attr{
		slog.String("model", model),
		slog.Int("loop_iteration", call.LoopIteration),
		slog.Int64("duration_ms", took.Milliseconds()),
	}
	if call.Purpose != "" {
		attrs = append(attrs, slog.String("purpose", call.Purpose))
	}
	if response != nil && response.Usage != nil {
		u := response.Usage
		attrs = append(attrs,
			slog.Int("input_tokens", u.InputTokens),
			slog.Int("cached_tokens", u.InputTokensDetails.CachedTokens),
			slog.Int("cache_write_tokens", u.InputTokensDetails.CacheWriteTokens),
			slog.Int("output_tokens", u.OutputTokens),
		)
	}
	level := slog.LevelInfo
	if err != nil {
		level = slog.LevelWarn
		attrs = append(attrs, slog.Any("error", err))
	}
	slog.LogAttrs(ctx, level, "model call finished", attrs...)
}

// withToolCallLog has every record logged with ctx say which tool call it
// belongs to.
func withToolCallLog(ctx context.Context, call *ToolCall) context.Context {
	if call == nil || call.FunctionCallMessage == nil {
		return ctx
	}
	return logattrs.With(ctx, slog.String("tool_name", call.Name), slog.String("tool_call_id", call.CallID))
}

// logToolCall says how a tool call ended and how long it took.
func logToolCall(ctx context.Context, err error, took time.Duration) {
	attrs := []slog.Attr{slog.Int64("duration_ms", took.Milliseconds())}
	level := slog.LevelInfo
	switch {
	case errors.Is(err, ErrToolCancelled):
		attrs = append(attrs, slog.Bool("cancelled", true))
	case err != nil:
		level = slog.LevelWarn
		attrs = append(attrs, slog.Any("error", err))
	}
	slog.LogAttrs(ctx, level, "tool call finished", attrs...)
}
