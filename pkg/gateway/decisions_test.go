package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/decisions"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/base"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

// stubServer answers one path with body and records what it was sent.
func stubServer(t *testing.T, path, body string) (*httptest.Server, *map[string]any, *http.Header) {
	t.Helper()
	got, headers := map[string]any{}, http.Header{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, path, r.URL.Path)
		raw, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(raw, &got))
		headers = r.Header.Clone()
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &got, &headers
}

func decisionClient(provider llm.ProviderName, baseURL, model string) *LLMClient {
	store := NewInMemoryConfigStore([]ProviderConfig{{ProviderName: provider, BaseURL: baseURL, ApiKeys: []*APIKeyConfig{{Name: "k", APIKey: "secret"}}}})
	return NewLLMClient(NewInternalLLMGateway(NewLLMGateway(store)), store, WithModel(provider, model), WithKey("secret"))
}

func routingQuestions() []decisions.Question {
	return []decisions.Question{
		decisions.Predicate("needs_tools", "Does answering need a tool?"),
		decisions.ChoiceOf("tier", "Which model tier should answer?",
			decisions.Choice{Value: "fast", Description: "Simple lookups"},
			decisions.Choice{Value: "strong"}),
		decisions.ScoreOf("difficulty", "How hard is the task?",
			decisions.Level{Label: "easy"}, decisions.Level{Label: "medium"}, decisions.Level{Label: "hard", Description: "multi-step"}),
	}
}

func TestOpenAIDecision(t *testing.T) {
	srv, got, headers := stubServer(t, "/decisions", `{
		"model": "gpt-6-luna",
		"answers": [
			{"type": "predicate", "name": "needs_tools", "probability": 0.9},
			{"type": "choice", "name": "tier", "choice": "strong", "confidence": 0.8,
			 "probabilities": [{"value": "fast", "probability": 0.2}, {"value": "strong", "probability": 0.8}]},
			{"type": "refusal", "name": "difficulty"}
		],
		"usage": {"input_tokens": 1200, "input_tokens_details": {"cached_tokens": 1024}, "output_tokens": 0}
	}`)
	client := decisionClient(llm.ProviderNameOpenAI, srv.URL, "gpt-6-luna")

	resp, err := client.NewDecision(t.Context(), &decisions.Request{
		Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
			responses.UserMessage("Schedule a movie block for Friday night"),
			{OfReasoning: &responses.ReasoningMessage{Summary: []responses.SummaryTextContent{{Text: "dropped"}}}},
		}},
		Questions: routingQuestions(),
	})
	require.NoError(t, err)

	require.Equal(t, "Bearer secret", headers.Get("Authorization"))
	require.Equal(t, "gpt-6-luna", (*got)["model"])
	require.Len(t, (*got)["input"], 1, "reasoning is not a Decisions input item")
	questions := (*got)["questions"].([]any)
	require.Equal(t, map[string]any{"type": "choice", "name": "tier", "instructions": "Which model tier should answer?",
		"choices": []any{map[string]any{"value": "fast", "description": "Simple lookups"}, map[string]any{"value": "strong"}}}, questions[1])
	require.Equal(t, "score", questions[2].(map[string]any)["type"])

	require.Equal(t, "OpenAI", resp.Provider)
	require.Equal(t, 1024, resp.Usage.CachedInputTokens)
	tier, ok := resp.Answer("tier")
	require.True(t, ok)
	require.Equal(t, "strong", tier.Choice)
	require.Equal(t, []decisions.ChoiceProbability{{Value: "fast", Probability: 0.2}, {Value: "strong", Probability: 0.8}}, tier.ChoiceProbabilities)
	require.Equal(t, 0.9, resp.Answers[0].Probability)
	require.Equal(t, decisions.AnswerRefusal, resp.Answers[2].Type)
}

func TestTypeSafeDecision(t *testing.T) {
	srv, got, headers := stubServer(t, "/v1/systemone", `{
		"model": "jev-1.14.0",
		"answers": {
			"needs_tools": {"type": "noul", "noul": 0.9},
			"tier": {"type": "choice", "choice": "strong", "confidence": 0.7, "probabilities": {"fast": 0.25, "strong": 0.75}},
			"difficulty": {"type": "score", "score": 1.7, "confidence": 0.55,
				"legend": {"0": "easy", "1": "medium", "2": "hard"}, "probabilities": {"0": 0.1, "1": 0.1, "2": 0.8}}
		},
		"usage": {"input_tokens": 120, "output_tokens": 12}
	}`)
	client := decisionClient(llm.ProviderNameTypeSafe, srv.URL, "jev-latest")

	resp, err := client.NewDecision(t.Context(), &decisions.Request{
		Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
			responses.UserMessage("What's on tonight?"),
			{OfFunctionCall: &responses.FunctionCallMessage{CallID: "c1", Name: "get_schedule", Arguments: `{"day":"today"}`}},
			{OfFunctionCallOutput: &responses.FunctionCallOutputMessage{CallID: "c1", Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr("News at 9")}}},
		}},
		Questions: routingQuestions(),
	})
	require.NoError(t, err)

	require.Equal(t, "Bearer secret", headers.Get("Authorization"))
	require.Equal(t, []any{
		map[string]any{"role": "user", "content": "What's on tonight?"},
		map[string]any{"type": "tool_call", "name": "get_schedule", "arguments": `{"day":"today"}`},
		map[string]any{"type": "tool_result", "output": "News at 9"},
	}, (*got)["state"])
	questions := (*got)["questions"].(map[string]any)
	require.Equal(t, map[string]any{"type": "noul", "instructions": "Does answering need a tool?"}, questions["needs_tools"])
	require.Equal(t, map[string]any{"fast": "Simple lookups", "strong": nil}, questions["tier"].(map[string]any)["criteria"])
	require.Equal(t, []any{"easy", "medium", map[string]any{"label": "hard", "description": "multi-step"}}, questions["difficulty"].(map[string]any)["criteria"])

	require.Equal(t, "TypeSafe", resp.Provider)
	require.Equal(t, "jev-1.14.0", resp.Model)
	require.Equal(t, []string{"needs_tools", "tier", "difficulty"}, []string{resp.Answers[0].Name, resp.Answers[1].Name, resp.Answers[2].Name}, "answers come back in question order")
	require.Equal(t, decisions.AnswerPredicate, resp.Answers[0].Type)
	require.Equal(t, 0.9, resp.Answers[0].Probability)
	require.Equal(t, "strong", resp.Answers[1].Choice)
	require.Equal(t, 0.75, resp.Answers[1].ChoiceProbabilities[1].Probability)
	require.Equal(t, 1.7, resp.Answers[2].Score)
	require.Equal(t, decisions.LevelProbability{Level: 2, Label: "hard", Probability: 0.8}, resp.Answers[2].LevelProbabilities[2])
}

// Unnamed questions get names on the wire and come back unnamed, in order.
func TestTypeSafeNamesUnnamedQuestions(t *testing.T) {
	srv, got, _ := stubServer(t, "/v1/systemone", `{"model": "jev-1.14.0", "answers": {"q0": {"type": "noul", "noul": 0.2}}, "usage": {}}`)
	resp, err := decisionClient(llm.ProviderNameTypeSafe, srv.URL, "jev-latest").NewDecision(t.Context(), &decisions.Request{
		Input:     responses.InputUnion{OfString: utils.Ptr("hello")},
		Questions: []decisions.Question{decisions.Predicate("", "Is this a greeting?")},
	})
	require.NoError(t, err)
	require.Equal(t, "hello", (*got)["state"])
	require.Contains(t, (*got)["questions"], "q0")
	require.Equal(t, decisions.Answer{Type: decisions.AnswerPredicate, Probability: 0.2}, resp.Answers[0])
}

func TestDecisionRequestsAreValidated(t *testing.T) {
	client := decisionClient(llm.ProviderNameTypeSafe, "http://unused.invalid", "jev-latest")
	for name, questions := range map[string][]decisions.Question{
		"no questions":    nil,
		"duplicate names": {decisions.Predicate("a", "x"), decisions.Predicate("a", "y")},
		"one choice":      {decisions.ChoiceOf("a", "x", decisions.Choice{Value: "only"})},
		"repeated choice": {decisions.ChoiceOf("a", "x", decisions.Choice{Value: "v"}, decisions.Choice{Value: "v"})},
		"one level":       {decisions.ScoreOf("a", "x", decisions.Level{Label: "l"})},
		"unknown type":    {{Type: "rank", Instructions: "x"}},
	} {
		_, err := client.NewDecision(t.Context(), &decisions.Request{Input: responses.InputUnion{OfString: utils.Ptr("x")}, Questions: questions})
		require.Error(t, err, name)
	}
}

func TestProvidersWithoutDecisionsSaySo(t *testing.T) {
	_, err := decisionClient(llm.ProviderNameAnthropic, "http://unused.invalid", "claude").NewDecision(t.Context(), &decisions.Request{
		Input: responses.InputUnion{OfString: utils.Ptr("x")}, Questions: []decisions.Question{decisions.Predicate("a", "x")},
	})
	require.ErrorIs(t, err, base.ErrDecisionsUnsupported)
}

// An assistant reply from history goes to the Decisions API as plain text:
// the API refuses output_text parts with null annotations.
func TestOpenAIDecisionSendsAssistantRepliesAsText(t *testing.T) {
	srv, got, _ := stubServer(t, "/decisions", `{"model": "gpt-6-luna", "answers": [{"type": "predicate", "name": "a", "probability": 0.5}], "usage": {}}`)
	_, err := decisionClient(llm.ProviderNameOpenAI, srv.URL, "gpt-6-luna").NewDecision(t.Context(), &decisions.Request{
		Input: responses.InputUnion{OfInputMessageList: responses.InputMessageList{
			responses.UserMessage("hi"),
			{OfOutputMessage: &responses.OutputMessage{ID: "msg_1", Role: "assistant", Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: "Hello!"}}}}},
		}},
		Questions: []decisions.Question{decisions.Predicate("a", "x")},
	})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"type": "message", "role": "assistant", "content": "Hello!"}, (*got)["input"].([]any)[1])
}
