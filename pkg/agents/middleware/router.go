package middleware

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// Decider chooses the model for a run from its first model call. A Target
// of "" keeps the agent's own model.
type Decider interface {
	Decide(ctx context.Context, call *agents.ModelCall, request *responses.Request) (responses.Routing, error)
}

// DeciderFunc lets a function, rules say, be a Decider.
type DeciderFunc func(ctx context.Context, call *agents.ModelCall, request *responses.Request) (responses.Routing, error)

func (f DeciderFunc) Decide(ctx context.Context, call *agents.ModelCall, request *responses.Request) (responses.Routing, error) {
	return f(ctx, call, request)
}

// Router sends each run of an agent to the model its Decider picks. It
// decides on the run's first model call and keeps that model for the rest of
// the run, so a tool loop stays on one model and its prompt cache. A new run
// (the user's next turn) decides again.
//
// Only the loop's own calls are routed: summaries and other calls with a
// Purpose keep their model. Register it before Fallback, so a routed model
// that fails still falls back. A Decider that fails leaves the agent's own
// model in place.
type Router struct {
	agents.NoopMiddleware
	decider Decider
}

var _ agents.Middleware = (*Router)(nil)

func NewRouter(decider Decider) *Router {
	return &Router{decider: decider}
}

func (m *Router) WrapModelCall(next agents.ModelCallFunc) agents.ModelCallFunc {
	return func(ctx context.Context, call *agents.ModelCall, request *responses.Request) (*responses.Response, error) {
		if call.Purpose != "" || call.Target != "" {
			return next(ctx, call, request)
		}

		var routing responses.Routing
		if call.Routing != nil {
			routing = *call.Routing
			routing.Pinned = true
		} else {
			decided, err := m.decider.Decide(ctx, call, request)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				slog.WarnContext(ctx, "routing decision failed; using the agent's model", slog.Any("error", err))
				decided = responses.Routing{Reason: "decision failed: " + err.Error()}
			}
			if t := decided.Target; t != "" {
				if parts := strings.SplitN(t, "/", 2); len(parts) != 2 || parts[0] == "" || parts[1] == "" {
					return nil, policyFinished(fmt.Errorf("routing target %q must be Provider/model", t))
				}
			}
			routing = decided
		}

		c, r := *call, *request
		if routing.Target != "" {
			c.Target, c.Model, r.Model = routing.Target, routing.Target, routing.Target
		}
		response, err := next(ctx, &c, &r)
		if response != nil {
			response.Routing = &routing
		}
		return response, err
	}
}
