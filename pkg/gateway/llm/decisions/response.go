package decisions

type AnswerType string

const (
	AnswerPredicate AnswerType = "predicate"
	AnswerChoice    AnswerType = "choice"
	AnswerScore     AnswerType = "score"
	// AnswerRefusal means the model declined the question; the request's
	// other answers still stand.
	AnswerRefusal AnswerType = "refusal"
)

type Response struct {
	ID       string `json:"id,omitempty"`
	Model    string `json:"model"`
	Provider string `json:"provider,omitempty"`
	// Answers are in the order of the request's questions.
	Answers []Answer `json:"answers"`
	Usage   Usage    `json:"usage"`
}

type Answer struct {
	Type AnswerType `json:"type"`
	Name string     `json:"name,omitempty"`

	// Probability is a predicate's chance of being true, 0 to 1.
	Probability float64 `json:"probability,omitempty"`

	// Choice is the chosen value, with each choice's probability.
	Choice              string              `json:"choice,omitempty"`
	ChoiceProbabilities []ChoiceProbability `json:"choice_probabilities,omitempty"`

	// Score is the probability-weighted mean level index, so it can fall
	// between levels, with each level's probability.
	Score              float64            `json:"score,omitempty"`
	LevelProbabilities []LevelProbability `json:"level_probabilities,omitempty"`

	// Confidence is the provider's confidence in a choice or score, 0 to 1.
	Confidence float64 `json:"confidence,omitempty"`
}

type ChoiceProbability struct {
	Value       string  `json:"value"`
	Probability float64 `json:"probability"`
}

type LevelProbability struct {
	Level       int     `json:"level"`
	Label       string  `json:"label,omitempty"`
	Probability float64 `json:"probability"`
}

type Usage struct {
	InputTokens       int `json:"input_tokens"`
	CachedInputTokens int `json:"cached_input_tokens,omitempty"`
	OutputTokens      int `json:"output_tokens"`
}

// Answer returns the answer to the question named name.
func (r *Response) Answer(name string) (Answer, bool) {
	for _, a := range r.Answers {
		if a.Name == name {
			return a, true
		}
	}
	return Answer{}, false
}
