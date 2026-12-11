package agents

import (
	"context"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// WrapLLM is llm as the loop calls it.
func WrapLLM(llm llm.Provider) LLM {
	return &WrappedLLM{llm}
}

// CallModel makes one model call for the agent outside any run, through its
// model middleware. call says who it is for (Principal) and what for
// (Purpose); it is not streamed. A request the gateway declines returns its
// llm.DeclinedError.
func (e *Agent) CallModel(ctx context.Context, call *ModelCall, request *responses.Request) (*responses.Response, error) {
	described := ModelCall{}
	if call != nil {
		described = *call
	}
	if described.AgentName == "" {
		described.AgentName = e.Name
	}
	described.Model = request.Model
	if described.Target != "" {
		described.Model = described.Target
	}
	return ExecuteModelCallWithMiddleware(ctx, e.callerMiddlewares, &described, request, func(ctx context.Context, call *ModelCall, request *responses.Request) (*responses.Response, error) {
		return e.llm.NewStreamingResponses(ctx, call, request, func(*responses.ResponseChunk) {})
	})
}
