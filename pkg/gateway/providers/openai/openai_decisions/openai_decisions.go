// Package openai_decisions converts to and from OpenAI's Decisions API.
//
// Endpoint: POST /v1/decisions
package openai_decisions

import (
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/decisions"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

type Request struct {
	Model     string               `json:"model"`
	Input     responses.InputUnion `json:"input"`
	Questions []Question           `json:"questions"`
}

type Question struct {
	Type         decisions.QuestionType `json:"type"`
	Name         string                 `json:"name,omitempty"`
	Instructions string                 `json:"instructions"`
	Choices      []decisions.Choice     `json:"choices,omitempty"`
	Levels       []decisions.Level      `json:"levels,omitempty"`
}

type Response struct {
	Answers []Answer `json:"answers"`
	Model   string   `json:"model"`
	Usage   Usage    `json:"usage"`
}

type Answer struct {
	Type          decisions.AnswerType `json:"type"`
	Name          *string              `json:"name"`
	Probability   float64              `json:"probability"`
	Choice        any                  `json:"choice"`
	Score         float64              `json:"score"`
	Confidence    float64              `json:"confidence"`
	Probabilities []Probability        `json:"probabilities"`
}

// Probability is a choice's (value is the choice) or a score level's (value
// is the level index, with its label).
type Probability struct {
	Value       any     `json:"value"`
	Label       string  `json:"label"`
	Probability float64 `json:"probability"`
}

type Usage struct {
	InputTokens        int `json:"input_tokens"`
	InputTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens int `json:"output_tokens"`
}

func NativeRequestToRequest(in *decisions.Request) *Request {
	out := &Request{Model: in.Model, Input: decisionInput(in.Input)}
	for _, q := range in.Questions {
		out.Questions = append(out.Questions, Question{
			Type: q.Type, Name: q.Name, Instructions: q.Instructions, Choices: q.Choices, Levels: q.Levels,
		})
	}
	return out
}

// decisionInput keeps the items the Decisions API takes: messages, function
// calls and their outputs. Reasoning and server-side tool calls are dropped,
// and SDK-only fields (thought signatures) removed.
func decisionInput(in responses.InputUnion) responses.InputUnion {
	if in.OfInputMessageList == nil {
		return in
	}
	clean := responses.WithoutSDKFields(&responses.Request{Input: in}).Input
	items := make(responses.InputMessageList, 0, len(clean.OfInputMessageList))
	for _, m := range clean.OfInputMessageList {
		switch {
		case m.OfOutputMessage != nil:
			// An assistant reply goes as its text: the API refuses its
			// output_text parts' null annotations.
			items = append(items, assistantText(m.OfOutputMessage))
		case m.OfEasyInput != nil:
			easy := *m.OfEasyInput
			easy.Content.OfInputMessageList = withAnnotations(easy.Content.OfInputMessageList)
			items = append(items, responses.InputMessageUnion{OfEasyInput: &easy})
		case m.OfInputMessage != nil:
			msg := *m.OfInputMessage
			msg.Content = withAnnotations(msg.Content)
			items = append(items, responses.InputMessageUnion{OfInputMessage: &msg})
		case m.OfFunctionCall != nil || m.OfFunctionCallOutput != nil:
			items = append(items, m)
		}
	}
	return responses.InputUnion{OfInputMessageList: items}
}

func assistantText(m *responses.OutputMessage) responses.InputMessageUnion {
	text := ""
	if m.Content != nil {
		for _, c := range *m.Content {
			if c.OfOutputText != nil {
				text += c.OfOutputText.Text
			}
		}
	}
	return responses.InputMessageUnion{OfEasyInput: &responses.EasyMessage{
		Role: constants.RoleAssistant, Content: responses.EasyInputContentUnion{OfString: &text},
	}}
}

// withAnnotations copies content, giving output_text parts an empty
// annotation list where they have none.
func withAnnotations(content responses.InputContent) responses.InputContent {
	if content == nil {
		return nil
	}
	out := make(responses.InputContent, len(content))
	for i, c := range content {
		if c.OfOutputText != nil && c.OfOutputText.Annotations == nil {
			text := *c.OfOutputText
			text.Annotations = []responses.Annotation{}
			c.OfOutputText = &text
		}
		out[i] = c
	}
	return out
}

func (r *Response) ToNativeResponse() *decisions.Response {
	out := &decisions.Response{
		Model: r.Model,
		Usage: decisions.Usage{
			InputTokens:       r.Usage.InputTokens,
			CachedInputTokens: r.Usage.InputTokensDetails.CachedTokens,
			OutputTokens:      r.Usage.OutputTokens,
		},
	}
	for _, a := range r.Answers {
		answer := decisions.Answer{Type: a.Type, Confidence: a.Confidence}
		if a.Name != nil {
			answer.Name = *a.Name
		}
		switch a.Type {
		case decisions.AnswerPredicate:
			answer.Probability = a.Probability
		case decisions.AnswerChoice:
			answer.Choice = valueString(a.Choice)
			for _, p := range a.Probabilities {
				answer.ChoiceProbabilities = append(answer.ChoiceProbabilities, decisions.ChoiceProbability{
					Value: valueString(p.Value), Probability: p.Probability,
				})
			}
		case decisions.AnswerScore:
			answer.Score = a.Score
			for _, p := range a.Probabilities {
				level, _ := p.Value.(float64)
				answer.LevelProbabilities = append(answer.LevelProbabilities, decisions.LevelProbability{
					Level: int(level), Label: p.Label, Probability: p.Probability,
				})
			}
		}
		out.Answers = append(out.Answers, answer)
	}
	return out
}

// valueString reads a choice value, which the API allows to be a string or a
// boolean.
func valueString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	}
	return ""
}
