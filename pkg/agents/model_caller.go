package agents

import (
	"context"
	"errors"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// ModelCallPurposeSummary marks the call a summarizer makes to compact a
// thread's history.
const ModelCallPurposeSummary = "summary"

// ErrModelCallSkipped is what a middleware returns to decline a call that is
// not the loop's own, such as a summary over budget. The caller goes on
// without it instead of failing the run. The loop's calls are declined with
// ModelCallText.
var ErrModelCallSkipped = errors.New("model call skipped")

// modelCaller makes a run's model calls outside its loop. It is the one path
// such a call takes: through the model middleware, as a ModelCall of the run.
type modelCaller struct {
	llm         LLM
	middlewares []ModelCallMiddleware
	call        ModelCall
}

// NewModelCaller returns the caller for a run's calls outside its loop: llm
// through middlewares, each call described by call. call.Purpose says what the
// calls are for.
func NewModelCaller(llm LLM, middlewares []ModelCallMiddleware, call *ModelCall) history.ModelCaller {
	if call == nil {
		call = &ModelCall{}
	}
	return &modelCaller{llm: llm, middlewares: middlewares, call: *call}
}

// ModelCallOf returns the call caller makes, or nil when it is not one of
// NewModelCaller's. A durable runtime sends it across its boundary and builds
// the caller again on the far side.
func ModelCallOf(caller history.ModelCaller) *ModelCall {
	c, ok := caller.(*modelCaller)
	if !ok {
		return nil
	}
	call := c.call
	return &call
}

func (c *modelCaller) CallModel(ctx context.Context, target string, request *responses.Request) (*responses.Response, error) {
	call := c.call
	call.Model = request.Model
	if target != "" {
		call.Target, call.Model = target, target
	}
	return ExecuteModelCallWithMiddleware(ctx, c.middlewares, &call, request, func(ctx context.Context, call *ModelCall, request *responses.Request) (*responses.Response, error) {
		return c.llm.NewStreamingResponses(ctx, call, request, func(*responses.ResponseChunk) {})
	})
}

// WrapLLM is provider as the loop calls it.
func WrapLLM(provider llm.Provider) LLM {
	return &WrappedLLM{provider}
}

// CallModel makes one model call for the agent outside any run, through its
// model middleware. call says who it is for (Principal) and what for
// (Purpose); it is not streamed.
func (e *Agent) CallModel(ctx context.Context, call *ModelCall, request *responses.Request) (*responses.Response, error) {
	if call == nil {
		call = &ModelCall{}
	}
	described := *call
	if described.AgentName == "" {
		described.AgentName = e.Name
	}
	return NewModelCaller(e.llm, e.callerMiddlewares, &described).CallModel(ctx, call.Target, request)
}
