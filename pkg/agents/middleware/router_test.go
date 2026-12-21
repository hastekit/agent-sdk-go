package middleware

import (
	"context"
	"errors"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/decisions"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

func fixedDecider(r responses.Routing, err error, calls *int) Decider {
	return DeciderFunc(func(context.Context, *agents.ModelCall, *responses.Request) (responses.Routing, error) {
		*calls++
		return r, err
	})
}

// routeOnce runs one call through the router and returns where it was sent.
func routeOnce(t *testing.T, router *Router, call *agents.ModelCall) (target, model string, resp *responses.Response, err error) {
	t.Helper()
	request := &responses.Request{Model: "agent-model"}
	resp, err = agents.ExecuteModelCallWithMiddleware(t.Context(), []agents.ModelCallMiddleware{router}, call, request,
		func(_ context.Context, c *agents.ModelCall, r *responses.Request) (*responses.Response, error) {
			target, model = c.Target, r.Model
			return agents.ModelCallText("ok"), nil
		})
	require.Equal(t, "agent-model", request.Model, "the caller's request is untouched")
	return target, model, resp, err
}

func TestRouterSendsTheCallWhereTheDeciderSays(t *testing.T) {
	calls := 0
	routing := responses.Routing{Target: "OpenAI/gpt-5.5", Tier: "strong", Confidence: 0.8}
	call := &agents.ModelCall{}
	target, model, resp, err := routeOnce(t, NewRouter(fixedDecider(routing, nil, &calls)), call)
	require.NoError(t, err)
	require.Equal(t, "OpenAI/gpt-5.5", target)
	require.Equal(t, "OpenAI/gpt-5.5", model)
	require.Equal(t, &routing, resp.Routing)
	require.Empty(t, call.Target, "the caller's call is untouched")
	require.Equal(t, 1, calls)
}

func TestRouterKeepsTheRunsChoice(t *testing.T) {
	calls := 0
	earlier := &responses.Routing{Target: "Anthropic/claude-haiku-5-5", Tier: "fast"}
	target, _, resp, err := routeOnce(t, NewRouter(fixedDecider(responses.Routing{Target: "OpenAI/gpt-5.5"}, nil, &calls)),
		&agents.ModelCall{LoopIteration: 1, Routing: earlier})
	require.NoError(t, err)
	require.Zero(t, calls, "no second decision")
	require.Equal(t, "Anthropic/claude-haiku-5-5", target)
	require.True(t, resp.Routing.Pinned)
	require.False(t, earlier.Pinned)
}

func TestRouterLeavesOtherCallsAlone(t *testing.T) {
	calls := 0
	router := NewRouter(fixedDecider(responses.Routing{Target: "OpenAI/gpt-5.5"}, nil, &calls))
	for _, call := range []*agents.ModelCall{{Purpose: "summarize"}, {Target: "Gemini/gemini-3-flash"}} {
		target, _, resp, err := routeOnce(t, router, call)
		require.NoError(t, err)
		require.Equal(t, call.Target, target)
		require.Nil(t, resp.Routing)
	}
	require.Zero(t, calls)
}

func TestRouterFallsBackToTheAgentsModel(t *testing.T) {
	calls := 0
	target, model, resp, err := routeOnce(t, NewRouter(fixedDecider(responses.Routing{}, errors.New("down"), &calls)), &agents.ModelCall{})
	require.NoError(t, err)
	require.Empty(t, target)
	require.Equal(t, "agent-model", model)
	require.Equal(t, "decision failed: down", resp.Routing.Reason)
}

func TestRouterRejectsABadTarget(t *testing.T) {
	calls := 0
	_, _, _, err := routeOnce(t, NewRouter(fixedDecider(responses.Routing{Target: "gpt-5.5"}, nil, &calls)), &agents.ModelCall{})
	require.ErrorContains(t, err, "must be Provider/model")
	require.True(t, agents.IsTerminalModelCallError(err))
}

// decisionModel answers decision requests with a script.
type decisionModel struct {
	llm.Provider
	answer decisions.Answer
	err    error
	got    *decisions.Request
}

func (m *decisionModel) NewDecision(_ context.Context, in *decisions.Request) (*decisions.Response, error) {
	m.got = in
	if m.err != nil {
		return nil, m.err
	}
	return &decisions.Response{Model: "gpt-6-luna", Answers: []decisions.Answer{m.answer}}, nil
}

var testTiers = []Tier{
	{Name: "fast", Description: "simple lookups", Target: "Anthropic/claude-haiku-5-5"},
	{Name: "strong", Description: "multi-step planning", Target: "OpenAI/gpt-5.5"},
	{Name: "default", Description: "everything else"},
}

func decide(t *testing.T, model *decisionModel, cfg TierDeciderConfig) responses.Routing {
	t.Helper()
	cfg.Model, cfg.Tiers = model, testTiers
	r, err := NewTierDecider(cfg).Decide(t.Context(), &agents.ModelCall{}, &responses.Request{
		Input: responses.InputUnion{OfString: utils.Ptr("plan next week")},
	})
	require.NoError(t, err)
	return r
}

func TestTierDeciderAsksOneChoiceQuestion(t *testing.T) {
	model := &decisionModel{answer: decisions.Answer{Type: decisions.AnswerChoice, Name: "tier", Choice: "strong", Confidence: 0.9}}
	r := decide(t, model, TierDeciderConfig{})
	require.Equal(t, responses.Routing{Target: "OpenAI/gpt-5.5", Tier: "strong", Confidence: 0.9, Reason: "decided by gpt-6-luna"}, r)

	q := model.got.Questions[0]
	require.Equal(t, decisions.QuestionChoice, q.Type)
	require.Equal(t, []decisions.Choice{{Value: "fast", Description: "simple lookups"}, {Value: "strong", Description: "multi-step planning"}, {Value: "default", Description: "everything else"}}, q.Choices)
	require.Equal(t, "plan next week", *model.got.Input.OfString)
}

func TestTierDeciderFallsBackToTheDefaultTier(t *testing.T) {
	unsure := &decisionModel{answer: decisions.Answer{Type: decisions.AnswerChoice, Name: "tier", Choice: "fast", Confidence: 0.4}}
	r := decide(t, unsure, TierDeciderConfig{MinConfidence: 0.6, Default: "strong"})
	require.Equal(t, "OpenAI/gpt-5.5", r.Target)
	require.Equal(t, 0.4, r.Confidence)
	require.Contains(t, r.Reason, "below 0.60")

	failing := &decisionModel{err: errors.New("503")}
	r = decide(t, failing, TierDeciderConfig{Default: "strong"})
	require.Equal(t, "OpenAI/gpt-5.5", r.Target)
	require.Contains(t, r.Reason, "decision failed: 503")

	refused := &decisionModel{answer: decisions.Answer{Type: decisions.AnswerRefusal, Name: "tier"}}
	r = decide(t, refused, TierDeciderConfig{})
	require.Empty(t, r.Target, "no default tier: the agent's own model")
	require.Equal(t, "no choice", r.Reason)
}

func TestRecentInputStartsAtAUserMessage(t *testing.T) {
	call := responses.InputMessageUnion{OfFunctionCall: &responses.FunctionCallMessage{CallID: "c"}}
	out := responses.InputMessageUnion{OfFunctionCallOutput: &responses.FunctionCallOutputMessage{CallID: "c"}}
	items := responses.InputMessageList{responses.UserMessage("a"), call, out, responses.UserMessage("b"), call, out}

	require.Equal(t, items[3:], RecentInput(responses.InputUnion{OfInputMessageList: items}, 4).OfInputMessageList)
	require.Equal(t, items[3:], RecentInput(responses.InputUnion{OfInputMessageList: items}, 2).OfInputMessageList, "never cut inside a turn")
	require.Len(t, RecentInput(responses.InputUnion{OfInputMessageList: items}, 10).OfInputMessageList, 6)
}
