// Package typesafe_decisions converts to and from TypeSafe's System One API,
// which serves the Jev decision models.
//
// Endpoint: POST /v1/systemone
package typesafe_decisions

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/decisions"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

type Request struct {
	Model string `json:"model"`
	// State is what the questions are about: a string, or JSON.
	State     any                 `json:"state"`
	Questions map[string]Question `json:"questions"`
}

type Question struct {
	// Type is noul (a predicate), choice or score.
	Type         string `json:"type"`
	Instructions string `json:"instructions,omitempty"`
	// Criteria is a choice's map of value to description, or a score's levels.
	Criteria any `json:"criteria,omitempty"`
}

type Response struct {
	Model   string            `json:"model"`
	Answers map[string]Answer `json:"answers"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

type Answer struct {
	Type          string             `json:"type"`
	Noul          float64            `json:"noul"`
	Choice        string             `json:"choice"`
	Score         float64            `json:"score"`
	Confidence    *float64           `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
}

// Converter keeps the question names it sent, since System One answers by
// name and native answers come back in question order.
type Converter struct {
	names     []string
	questions []decisions.Question
}

var ErrImagesUnsupported = errors.New("typesafe: image input is not supported yet")

func (c *Converter) NativeRequestToRequest(in *decisions.Request) (*Request, error) {
	state, err := stateOf(in.Input)
	if err != nil {
		return nil, err
	}
	out := &Request{Model: in.Model, State: state, Questions: map[string]Question{}}
	c.questions = in.Questions
	c.names = make([]string, len(in.Questions))
	for i, q := range in.Questions {
		name := q.Name
		if name == "" {
			name = "q" + strconv.Itoa(i)
		}
		c.names[i] = name
		tq := Question{Instructions: q.Instructions}
		switch q.Type {
		case decisions.QuestionPredicate:
			tq.Type = "noul"
		case decisions.QuestionChoice:
			tq.Type = "choice"
			criteria := map[string]any{}
			for _, ch := range q.Choices {
				if ch.Description == "" {
					criteria[ch.Value] = nil
				} else {
					criteria[ch.Value] = ch.Description
				}
			}
			tq.Criteria = criteria
		case decisions.QuestionScore:
			tq.Type = "score"
			levels := make([]any, len(q.Levels))
			for j, l := range q.Levels {
				if l.Description == "" {
					levels[j] = l.Label
				} else {
					levels[j] = map[string]string{"label": l.Label, "description": l.Description}
				}
			}
			tq.Criteria = levels
		default:
			return nil, fmt.Errorf("typesafe: unknown question type %q", q.Type)
		}
		if _, dup := out.Questions[name]; dup {
			return nil, fmt.Errorf("typesafe: question %q is named twice", name)
		}
		out.Questions[name] = tq
	}
	return out, nil
}

func (c *Converter) ToNativeResponse(r *Response) *decisions.Response {
	out := &decisions.Response{
		Model: r.Model,
		Usage: decisions.Usage{InputTokens: r.Usage.InputTokens, OutputTokens: r.Usage.OutputTokens},
	}
	for i, name := range c.names {
		q := c.questions[i]
		a, ok := r.Answers[name]
		answer := decisions.Answer{Name: q.Name}
		if a.Confidence != nil {
			answer.Confidence = *a.Confidence
		}
		switch {
		case !ok || a.Type == "refusal":
			answer.Type = decisions.AnswerRefusal
		case a.Type == "noul":
			answer.Type, answer.Probability = decisions.AnswerPredicate, a.Noul
		case a.Type == "choice":
			answer.Type, answer.Choice = decisions.AnswerChoice, a.Choice
			for _, ch := range q.Choices {
				answer.ChoiceProbabilities = append(answer.ChoiceProbabilities, decisions.ChoiceProbability{
					Value: ch.Value, Probability: a.Probabilities[ch.Value],
				})
			}
		case a.Type == "score":
			answer.Type, answer.Score = decisions.AnswerScore, a.Score
			for j, l := range q.Levels {
				answer.LevelProbabilities = append(answer.LevelProbabilities, decisions.LevelProbability{
					Level: j, Label: l.Label, Probability: a.Probabilities[strconv.Itoa(j)],
				})
			}
		default:
			answer.Type = decisions.AnswerType(a.Type)
		}
		out.Answers = append(out.Answers, answer)
	}
	return out
}

// stateOf is the input as System One state: text as it is, a conversation as
// a JSON list of its messages, tool calls and tool results.
func stateOf(in responses.InputUnion) (any, error) {
	if in.OfString != nil {
		return *in.OfString, nil
	}
	state := []map[string]any{}
	for _, m := range in.OfInputMessageList {
		switch {
		case m.OfEasyInput != nil:
			text, err := easyText(m.OfEasyInput.Content)
			if err != nil {
				return nil, err
			}
			state = append(state, map[string]any{"role": m.OfEasyInput.Role, "content": text})
		case m.OfInputMessage != nil:
			text, err := contentText(m.OfInputMessage.Content)
			if err != nil {
				return nil, err
			}
			state = append(state, map[string]any{"role": m.OfInputMessage.Role, "content": text})
		case m.OfOutputMessage != nil:
			text := ""
			if m.OfOutputMessage.Content != nil {
				for _, c := range *m.OfOutputMessage.Content {
					if c.OfOutputText != nil {
						text += c.OfOutputText.Text
					}
				}
			}
			state = append(state, map[string]any{"role": "assistant", "content": text})
		case m.OfFunctionCall != nil:
			state = append(state, map[string]any{"type": "tool_call", "name": m.OfFunctionCall.Name, "arguments": m.OfFunctionCall.Arguments})
		case m.OfFunctionCallOutput != nil:
			text := ""
			if s := m.OfFunctionCallOutput.Output.OfString; s != nil {
				text = *s
			}
			for _, o := range m.OfFunctionCallOutput.Output.OfList {
				if o.OfInputText != nil {
					text += o.OfInputText.Text
				}
			}
			state = append(state, map[string]any{"type": "tool_result", "output": text})
		}
	}
	return state, nil
}

func easyText(c responses.EasyInputContentUnion) (string, error) {
	if c.OfString != nil {
		return *c.OfString, nil
	}
	return contentText(c.OfInputMessageList)
}

func contentText(content responses.InputContent) (string, error) {
	text := ""
	for _, c := range content {
		switch {
		case c.OfInputText != nil:
			text += c.OfInputText.Text
		case c.OfOutputText != nil:
			text += c.OfOutputText.Text
		case c.OfInputImage != nil:
			return "", ErrImagesUnsupported
		}
	}
	return text, nil
}
