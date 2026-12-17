package llm

import (
	"errors"
	"net/http"
	"strings"
)

// ErrContextOverflow marks a request the provider refused because the prompt
// does not fit the model's context window. Durable runtimes rebuild it from
// their own error types, where a provider's *APIError does not survive.
var ErrContextOverflow = errors.New("context window exceeded")

// overflowPhrases are what providers say when the prompt is too long. Status
// codes alone cannot tell this from any other bad request.
var overflowPhrases = []string{
	"context_length_exceeded",       // OpenAI error code
	"maximum context length",        // OpenAI, OpenAI-compatible servers
	"context window",                // OpenAI Responses, xAI
	"prompt is too long",            // Anthropic
	"exceed context limit",          // Anthropic, input + max_tokens
	"input is too long",             // Bedrock
	"too many input tokens",         // Bedrock
	"input token count",             // Gemini
	"exceeds the maximum number of", // Gemini
	"context length",                // vLLM, Ollama and other servers
	"reduce the length of the",      // OpenAI chat completions
}

// IsContextOverflow reports whether err says the request did not fit the
// model's context window.
func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrContextOverflow) {
		return true
	}
	switch StatusCodeOf(err) {
	case 0, http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
	default:
		// A 429 that mentions tokens is a rate limit, not an overflow.
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "rate limit") || strings.Contains(msg, "per minute") {
		return false
	}
	if StatusCodeOf(err) == http.StatusRequestEntityTooLarge {
		return true
	}
	for _, phrase := range overflowPhrases {
		if strings.Contains(msg, phrase) {
			return true
		}
	}
	return false
}
