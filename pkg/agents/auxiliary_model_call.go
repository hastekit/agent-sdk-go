package agents

import (
	"context"
	"errors"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// ModelCallPurposeSummary marks the call a summarizer makes to compact a
// thread's history. The agent loop's own calls leave Purpose empty.
const ModelCallPurposeSummary = "summary"

// ErrModelCallSkipped is what a middleware returns to decline an auxiliary
// call, such as a summary over budget. The caller goes on without it instead
// of failing the run. Calls of the agent loop are declined with ModelCallText.
var ErrModelCallSkipped = errors.New("model call skipped")

type auxiliaryModelCallsKey struct{}

type auxiliaryModelCalls struct {
	middlewares []ModelCallMiddleware
	call        ModelCall
}

// WithAuxiliaryModelCalls binds the middlewares and call that model calls made
// on behalf of a run, outside its loop, run through. The loop binds them
// before it summarizes.
func WithAuxiliaryModelCalls(ctx context.Context, middlewares []ModelCallMiddleware, call *ModelCall) context.Context {
	if call == nil {
		call = &ModelCall{}
	}
	return context.WithValue(ctx, auxiliaryModelCallsKey{}, &auxiliaryModelCalls{middlewares: middlewares, call: *call})
}

// AuxiliaryModelCall returns a copy of the call bound to ctx, or nil. Durable
// runtimes send it across their activity boundary and bind it again there.
func AuxiliaryModelCall(ctx context.Context) *ModelCall {
	bound, _ := ctx.Value(auxiliaryModelCallsKey{}).(*auxiliaryModelCalls)
	if bound == nil {
		return nil
	}
	call := bound.call
	return &call
}

// CarryAuxiliaryModelCalls binds to to what from has bound, for a step that
// runs in-process under a context of its own.
func CarryAuxiliaryModelCalls(to, from context.Context) context.Context {
	bound, _ := from.Value(auxiliaryModelCallsKey{}).(*auxiliaryModelCalls)
	if bound == nil {
		return to
	}
	return context.WithValue(to, auxiliaryModelCallsKey{}, bound)
}

// ExecuteAuxiliaryModelCall runs invoke through the middlewares bound to ctx,
// as a call of the given purpose. With nothing bound it calls invoke directly.
func ExecuteAuxiliaryModelCall(ctx context.Context, purpose string, request *responses.Request, invoke func(context.Context, *responses.Request) (*responses.Response, error)) (*responses.Response, error) {
	bound, _ := ctx.Value(auxiliaryModelCallsKey{}).(*auxiliaryModelCalls)
	if bound == nil {
		return invoke(ctx, request)
	}
	call := bound.call
	call.Purpose = purpose
	call.Model = request.Model
	return ExecuteModelCallWithMiddleware(ctx, bound.middlewares, &call, request, func(ctx context.Context, _ *ModelCall, request *responses.Request) (*responses.Response, error) {
		return invoke(ctx, request)
	})
}
