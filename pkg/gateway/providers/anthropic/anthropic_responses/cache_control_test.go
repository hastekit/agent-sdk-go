package anthropic_responses

import (
	"strings"
	"testing"

	responses2 "github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cacheControlBody(t *testing.T, instructions *string, extraFields map[string]any) string {
	t.Helper()
	out := NativeRequestToRequest(&responses2.Request{
		Model:        "claude-test",
		Instructions: instructions,
		Input:        responses2.InputUnion{OfString: utils.Ptr("hello")},
		Parameters:   responses2.Parameters{ExtraFields: extraFields},
	})
	body, err := utils.MarshalJSON(out)
	require.NoError(t, err)
	return string(body)
}

func TestCacheControlAlsoMarksTheSystemPrompt(t *testing.T) {
	for name, tc := range map[string]struct {
		cacheControl map[string]any
		want         string
	}{
		"with ttl":    {map[string]any{"type": "ephemeral", "ttl": "1h"}, `"cache_control":{"type":"ephemeral","ttl":"1h"}`},
		"without ttl": {map[string]any{"type": "ephemeral"}, `"cache_control":{"type":"ephemeral"}`},
	} {
		t.Run(name, func(t *testing.T) {
			body := cacheControlBody(t, utils.Ptr("You are a scheduler."), map[string]any{"cache_control": tc.cacheControl})
			assert.Contains(t, body, `"system":[{"type":"text","text":"You are a scheduler.",`+tc.want+`}]`)
			assert.Equal(t, 2, strings.Count(body, tc.want), "the request level and the system prompt")
			assert.Equal(t, 2, strings.Count(body, "cache_control"))
		})
	}
}

func TestNoSystemBreakpointUnlessAsked(t *testing.T) {
	system := utils.Ptr("You are a scheduler.")
	assert.NotContains(t, cacheControlBody(t, system, nil), "cache_control")
	assert.NotContains(t, cacheControlBody(t, system, map[string]any{"other": "x"}), "cache_control")

	cacheControl := map[string]any{"cache_control": map[string]any{"type": "ephemeral"}}
	assert.Equal(t, 1, strings.Count(cacheControlBody(t, nil, cacheControl), "cache_control"))
}
