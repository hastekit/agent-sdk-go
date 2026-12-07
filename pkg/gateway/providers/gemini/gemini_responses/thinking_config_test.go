package gemini_responses

import (
	"testing"

	responses2 "github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Gemini has no progress updates and no display control, so Display leaves
// the thinking config as it was: thought summaries on, level from effort.
func TestThinkingConfig_DisplayHasNoGeminiEquivalent(t *testing.T) {
	withDisplay := &responses2.Request{
		Model: "gemini-3-flash-preview",
		Parameters: responses2.Parameters{
			Reasoning: &responses2.ReasoningParam{
				Effort:  utils.Ptr("high"),
				Display: responses2.ReasoningDisplayUpdates,
			},
		},
	}
	without := &responses2.Request{
		Model: "gemini-3-flash-preview",
		Parameters: responses2.Parameters{
			Reasoning: &responses2.ReasoningParam{Effort: utils.Ptr("high")},
		},
	}

	assert.Equal(t, NativeReasoningParamToGeminiThinkingConfig(without), NativeReasoningParamToGeminiThinkingConfig(withDisplay))
}

func TestThinkingConfig_DisplayWithoutEffort(t *testing.T) {
	// A reasoning config meant for Claude may set only Display; this used to
	// dereference a nil Effort.
	in := &responses2.Request{
		Model: "gemini-3-flash-preview",
		Parameters: responses2.Parameters{
			Reasoning: &responses2.ReasoningParam{Display: responses2.ReasoningDisplayUpdates},
		},
	}

	cfg := NativeReasoningParamToGeminiThinkingConfig(in)

	require.NotNil(t, cfg)
	assert.True(t, *cfg.IncludeThoughts)
	assert.Nil(t, cfg.ThinkingLevel, "no effort, so the model's default level")
}
