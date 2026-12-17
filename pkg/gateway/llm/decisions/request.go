// Package decisions is the gateway's native shape for decision models: models
// that answer typed questions about an input (a probability, a choice, a
// score) instead of writing text. Providers: OpenAI's Decisions API and
// TypeSafe's Jev.
package decisions

import (
	"errors"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

type QuestionType string

const (
	// QuestionPredicate asks how likely a statement is to be true.
	QuestionPredicate QuestionType = "predicate"
	// QuestionChoice asks which of a set of values fits best.
	QuestionChoice QuestionType = "choice"
	// QuestionScore asks where the input falls on an ordered scale.
	QuestionScore QuestionType = "score"
)

type Request struct {
	Model string `json:"model"`
	// Input is what the questions are about: text, or a conversation as
	// Responses items (messages, function calls and their outputs).
	Input     responses.InputUnion `json:"input"`
	Questions []Question           `json:"questions"`
}

type Question struct {
	Type QuestionType `json:"type"`
	// Name identifies the answer. Names must be unique when given; an
	// unnamed question is answered in its position.
	Name         string `json:"name,omitempty"`
	Instructions string `json:"instructions"`
	// Choices are the values a choice question picks from.
	Choices []Choice `json:"choices,omitempty"`
	// Levels are a score question's scale, lowest first. A level's score is
	// its index.
	Levels []Level `json:"levels,omitempty"`
}

type Choice struct {
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

type Level struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// Predicate, ChoiceOf and ScoreOf build questions.
func Predicate(name, instructions string) Question {
	return Question{Type: QuestionPredicate, Name: name, Instructions: instructions}
}

func ChoiceOf(name, instructions string, choices ...Choice) Question {
	return Question{Type: QuestionChoice, Name: name, Instructions: instructions, Choices: choices}
}

func ScoreOf(name, instructions string, levels ...Level) Question {
	return Question{Type: QuestionScore, Name: name, Instructions: instructions, Levels: levels}
}

// Validate checks what every provider requires of a request.
func (r *Request) Validate() error {
	if len(r.Questions) == 0 {
		return errors.New("decisions: at least one question is required")
	}
	names := map[string]bool{}
	for i, q := range r.Questions {
		label := fmt.Sprintf("question %d", i)
		if q.Name != "" {
			label = fmt.Sprintf("question %q", q.Name)
			if names[q.Name] {
				return fmt.Errorf("decisions: %s is named twice", label)
			}
			names[q.Name] = true
		}
		switch q.Type {
		case QuestionPredicate:
		case QuestionChoice:
			if len(q.Choices) < 2 {
				return fmt.Errorf("decisions: %s needs at least two choices", label)
			}
			values := map[string]bool{}
			for _, c := range q.Choices {
				if values[c.Value] {
					return fmt.Errorf("decisions: %s has choice %q twice", label, c.Value)
				}
				values[c.Value] = true
			}
		case QuestionScore:
			if len(q.Levels) < 2 || len(q.Levels) > 10 {
				return fmt.Errorf("decisions: %s needs 2 to 10 levels", label)
			}
		default:
			return fmt.Errorf("decisions: %s has unknown type %q", label, q.Type)
		}
	}
	return nil
}
