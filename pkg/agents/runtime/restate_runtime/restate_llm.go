package restate_runtime

import (
	"context"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	restate "github.com/restatedev/sdk-go"
)

// ModelCallFailedErrorCode marks an LLM step failure Restate must not retry: a
// retry or fallback policy that ran to its end, a stream that had already
// reached the client, or a middleware's own error, which would only be refused
// again — see agents.IsTerminalModelCallError. Untyped for the same reason
// ToolCancelledErrorCode is.
const ModelCallFailedErrorCode = 597

// ContextOverflowErrorCode marks an LLM step the provider refused as too long
// for the model. Retrying the same prompt would only be refused again; the
// workflow compacts instead (see llm.ErrContextOverflow).
const ContextOverflowErrorCode = 596

type RestateLLM struct {
	restateCtx restate.WorkflowContext
	wrappedLLM llm.Provider

	// middlewares are the agent's real model-call middlewares, whose wraps run here,
	// inside the step.
	middlewares []agents.ModelCallMiddleware
}

func NewRestateLLM(restateCtx restate.WorkflowContext, wrappedLLM llm.Provider, broker agents.StreamBroker, streamID string, middlewares ...agents.ModelCallMiddleware) agents.LLM {
	return &RestateLLM{
		restateCtx:  restateCtx,
		wrappedLLM:  wrappedLLM,
		middlewares: append([]agents.ModelCallMiddleware{agents.StopMiddleware{Watcher: agents.StopWatcherFrom(broker), StreamID: streamID}, agents.TimestampMiddleware{}}, middlewares...),
	}
}

func (l *RestateLLM) NewStreamingResponses(ctx context.Context, call *agents.ModelCall, in *responses.Request, cb func(chunk *responses.ResponseChunk)) (*responses.Response, error) {
	resp, err := restate.Run(l.restateCtx, func(ctx restate.RunContext) (*responses.Response, error) {
		return l.invoke(ctx, call, in, cb)
	}, restate.WithName("LLMCall"))

	// A call the stop cut short comes back as a terminal step failure. Report
	// it as the stop it is, so the loop ends the run cleanly instead of failing
	// it — the error code is all that survives the journal.
	if err != nil && wasCancelled(err) {
		return nil, agents.ErrModelCallStopped
	}
	if err != nil && restate.ErrorCode(err) == ContextOverflowErrorCode {
		return nil, fmt.Errorf("%w: %w", llm.ErrContextOverflow, err)
	}
	return resp, err
}

// invoke is the body of the LLM step: where the model is really called, where
// the stop is watched, and where the middlewares' WrapModelCall runs — around the
// request as it arrived, so what the wraps hand the provider (the bytes behind
// an attachment file_id) reaches it and never the journal.
func (l *RestateLLM) invoke(ctx context.Context, call *agents.ModelCall, in *responses.Request, cb func(chunk *responses.ResponseChunk)) (*responses.Response, error) {
	resp, err := agents.ExecuteModelCallWithMiddleware(ctx, l.middlewares, call, in, func(ctx context.Context, call *agents.ModelCall, in *responses.Request) (*responses.Response, error) {
		return agents.InvokeModelCall(ctx, l.wrappedLLM, call, in, func(chunk *responses.ResponseChunk) {
			cb(chunk)
		})
	})
	if err != nil {
		// Completed resilience policies, published streams and a
		// middleware's own refusal must not be restarted by step retries.
		// Stops retain their own error code; a provider's failure stays
		// retryable, as any step failure is.
		if !stoppedWork(err) && llm.IsContextOverflow(err) {
			return nil, restate.TerminalError(err, ContextOverflowErrorCode)
		}
		if !stoppedWork(err) && agents.IsTerminalModelCallError(err) {
			return nil, restate.TerminalError(err, ModelCallFailedErrorCode)
		}
		return nil, cancellationError(err)
	}

	return resp, nil
}
