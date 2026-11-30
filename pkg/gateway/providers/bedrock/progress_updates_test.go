package bedrock_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/bedrock"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const bedrockUpdateText = "Confirmed the retry path never refreshes the expired token. Editing auth.py to add the refresh call."

func TestBedrockStreaming_ProgressUpdates(t *testing.T) {
	body := stream(
		event("messageStart", `{"role":"assistant"}`),
		event("contentBlockDelta", `{"contentBlockIndex":0,"delta":{"reasoningContent":{"signature":"EqMBCkYICxIM-reasoning"}}}`),
		event("contentBlockStop", `{"contentBlockIndex":0}`),
		event("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"reasoningContent":{"text":"`+bedrockUpdateText+`"}}}`),
		event("contentBlockDelta", `{"contentBlockIndex":1,"delta":{"reasoningContent":{"signature":"Es8CCkYICxIM-update"}}}`),
		event("contentBlockStop", `{"contentBlockIndex":1}`),
		event("contentBlockStart", `{"contentBlockIndex":2,"start":{"toolUse":{"toolUseId":"tooluse_01","name":"edit_file"}}}`),
		event("contentBlockDelta", `{"contentBlockIndex":2,"delta":{"toolUse":{"input":"{\"path\":\"auth.py\"}"}}}`),
		event("contentBlockStop", `{"contentBlockIndex":2}`),
		event("messageStop", `{"stopReason":"tool_use"}`),
		event("metadata", `{"usage":{"inputTokens":120,"outputTokens":80,"totalTokens":200}}`),
	)

	var sentBody string
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		sentBody = string(b)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	chunks, err := bedrock.NewClient(&bedrock.ClientOptions{HTTPClient: client}).NewStreamingResponses(ctx, &responses.Request{
		Model: "global.anthropic.claude-opus-5-5",
		Input: responses.InputUnion{OfString: utils.Ptr("Fix the login test.")},
		Parameters: responses.Parameters{
			Reasoning: &responses.ReasoningParam{
				Effort:  utils.Ptr("high"),
				Display: responses.ReasoningDisplayUpdates,
			},
		},
	})
	require.NoError(t, err)

	var updates []string
	var completed []responses.OutputMessageUnion
	for chunk := range chunks {
		require.Nil(t, chunk.OfError)
		if chunk.OfOutputItemDone != nil && chunk.OfOutputItemDone.Item.IsProgressUpdate() {
			updates = append(updates, (*chunk.OfOutputItemDone.Item.Content)[0].OfOutputText.Text)
		}
		if chunk.OfResponseCompleted != nil {
			completed = chunk.OfResponseCompleted.Response.Output
		}
	}

	assert.Contains(t, sentBody, `"thinking":{"type":"adaptive","display":"updates"}`)
	assert.Contains(t, sentBody, `"anthropic_beta":["thinking-display-updates-2026-08-18"]`)
	assert.Contains(t, sentBody, `"output_config":{"effort":"high"}`)

	assert.Equal(t, []string{bedrockUpdateText}, updates)
	require.Len(t, completed, 3)
	assert.False(t, completed[0].IsProgressUpdate())
	assert.True(t, completed[1].IsProgressUpdate())
	require.NotNil(t, completed[2].OfFunctionCall)
}
