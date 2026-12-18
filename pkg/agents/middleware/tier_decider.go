package middleware

import (
	"context"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/decisions"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// Tier is one model a TierDecider can pick, described for the decision model.
type Tier struct {
	Name        string
	Description string
	// Target is "Provider/model"; empty is the agent's own model.
	Target string
}

type TierDeciderConfig struct {
	// Model is the decision model, e.g. client.Model("OpenAI/gpt-6-luna")
	// or client.Model("TypeSafe/jev-latest").
	Model llm.Provider
	Tiers []Tier
	// Instructions is the question asked; a default asks which tier should
	// handle the latest request.
	Instructions string
	// MinConfidence sends a less confident choice to Default.
	MinConfidence float64
	// Default names the tier used when the choice is not confident enough
	// or the decision fails; empty is the agent's own model.
	Default string
	// Input is what the decision model reads. The default is the request's
	// last 20 items, starting at a user message.
	Input func(*responses.Request) responses.InputUnion
}

// TierDecider picks a tier with one choice question to a decision model.
type TierDecider struct {
	cfg TierDeciderConfig
}

func NewTierDecider(cfg TierDeciderConfig) *TierDecider {
	if cfg.Instructions == "" {
		cfg.Instructions = "Which model tier should handle the user's latest request in this conversation?"
	}
	if cfg.Input == nil {
		cfg.Input = func(r *responses.Request) responses.InputUnion { return RecentInput(r.Input, 20) }
	}
	return &TierDecider{cfg: cfg}
}

const tierQuestion = "tier"

func (d *TierDecider) Decide(ctx context.Context, call *agents.ModelCall, request *responses.Request) (responses.Routing, error) {
	if d.cfg.Model == nil || len(d.cfg.Tiers) < 2 {
		return responses.Routing{}, fmt.Errorf("tier decider needs a model and at least two tiers")
	}
	choices := make([]decisions.Choice, len(d.cfg.Tiers))
	for i, t := range d.cfg.Tiers {
		choices[i] = decisions.Choice{Value: t.Name, Description: t.Description}
	}
	model := d.cfg.Model
	if bindable, ok := model.(llm.CallProvider); ok && !call.Principal.IsZero() {
		model = bindable.For(llm.Call{Principal: call.Principal})
	}
	resp, err := model.NewDecision(ctx, &decisions.Request{
		Input:     d.cfg.Input(request),
		Questions: []decisions.Question{decisions.ChoiceOf(tierQuestion, d.cfg.Instructions, choices...)},
	})
	if err != nil {
		if ctx.Err() != nil {
			return responses.Routing{}, ctx.Err()
		}
		return d.fallback("decision failed: " + err.Error())
	}
	answer, ok := resp.Answer(tierQuestion)
	if !ok || answer.Type != decisions.AnswerChoice {
		return d.fallback("no choice")
	}
	confidence := answer.Confidence
	tier, ok := d.tier(answer.Choice)
	if !ok {
		return d.fallback(fmt.Sprintf("unknown tier %q", answer.Choice))
	}
	if confidence < d.cfg.MinConfidence {
		r, err := d.fallback(fmt.Sprintf("%s at confidence %.2f, below %.2f", tier.Name, confidence, d.cfg.MinConfidence))
		r.Confidence = confidence
		return r, err
	}
	return responses.Routing{Target: tier.Target, Tier: tier.Name, Confidence: confidence, Reason: "decided by " + resp.Model}, nil
}

func (d *TierDecider) tier(name string) (Tier, bool) {
	for _, t := range d.cfg.Tiers {
		if t.Name == name {
			return t, true
		}
	}
	return Tier{}, false
}

// fallback routes to the Default tier, or the agent's own model.
func (d *TierDecider) fallback(reason string) (responses.Routing, error) {
	if d.cfg.Default == "" {
		return responses.Routing{Reason: reason}, nil
	}
	t, ok := d.tier(d.cfg.Default)
	if !ok {
		return responses.Routing{}, fmt.Errorf("default tier %q is not a tier", d.cfg.Default)
	}
	return responses.Routing{Target: t.Target, Tier: t.Name, Reason: reason + "; default tier"}, nil
}

// RecentInput is at most the last max items of in, starting at a user
// message so no tool result is cut from its call.
func RecentInput(in responses.InputUnion, max int) responses.InputUnion {
	items := in.OfInputMessageList
	if items == nil || len(items) <= max {
		return in
	}
	tail := items[len(items)-max:]
	for i, m := range tail {
		if isUserMessage(m) {
			return responses.InputUnion{OfInputMessageList: tail[i:]}
		}
	}
	// No user message in reach: the last one, and everything after it.
	for i := len(items) - max - 1; i >= 0; i-- {
		if isUserMessage(items[i]) {
			return responses.InputUnion{OfInputMessageList: items[i:]}
		}
	}
	return in
}

func isUserMessage(m responses.InputMessageUnion) bool {
	return (m.OfEasyInput != nil && m.OfEasyInput.Role == constants.RoleUser) ||
		(m.OfInputMessage != nil && m.OfInputMessage.Role == constants.RoleUser)
}
