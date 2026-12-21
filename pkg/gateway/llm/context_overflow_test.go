package llm

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsContextOverflow(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"sentinel", fmt.Errorf("activity: %w", ErrContextOverflow), true},
		{"openai", &APIError{StatusCode: 400, Message: "This model's maximum context length is 128000 tokens. However, your messages resulted in 130000 tokens."}, true},
		{"anthropic", &APIError{StatusCode: 400, Message: "prompt is too long: 210000 tokens > 200000 maximum"}, true},
		{"gemini", &APIError{StatusCode: 400, Message: "The input token count (1200000) exceeds the maximum number of tokens allowed (1048576)."}, true},
		{"bedrock", &APIError{StatusCode: 400, Message: "Input is too long for requested model."}, true},
		{"payload too large", &APIError{StatusCode: 413, Message: "request entity too large"}, true},
		{"wrapped", fmt.Errorf("model call: %w", &APIError{StatusCode: 400, Message: "prompt is too long"}), true},
		{"rate limit", &APIError{StatusCode: 429, Message: "Rate limit reached: too many input tokens per minute"}, false},
		{"other bad request", &APIError{StatusCode: 400, Message: "invalid tool schema"}, false},
		{"server error", &APIError{StatusCode: 500, Message: "prompt is too long"}, false},
		{"plain", errors.New("connection reset"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsContextOverflow(tc.err); got != tc.want {
				t.Fatalf("IsContextOverflow(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
