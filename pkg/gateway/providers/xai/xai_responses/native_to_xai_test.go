package xai_responses

import (
	"testing"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeRequestToRequest_DropsEffortAndDisplayOnACopy(t *testing.T) {
	in := &responses.Request{
		Model: "grok-4",
		Parameters: responses.Parameters{
			Reasoning: &responses.ReasoningParam{
				Effort:  utils.Ptr("high"),
				Display: responses.ReasoningDisplayUpdates,
			},
		},
	}

	out := NativeRequestToRequest(in)

	body, err := sonic.Marshal(out)
	require.NoError(t, err)
	assert.NotContains(t, string(body), `"display"`)
	assert.Nil(t, out.Reasoning.Effort)

	// The caller's request, which a fallback to another provider may reuse,
	// keeps its settings.
	require.NotNil(t, in.Reasoning.Effort)
	assert.Equal(t, "high", *in.Reasoning.Effort)
	assert.Equal(t, responses.ReasoningDisplayUpdates, in.Reasoning.Display)
}
