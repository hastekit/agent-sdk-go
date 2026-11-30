package anthropic

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/providers/anthropic/anthropic_responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// fakeClient answers every request with the fixture file and records the
// request it was sent.
func fakeClient(t *testing.T, fixture, contentType string, sent **http.Request, body *string) *Client {
	t.Helper()
	data, err := os.ReadFile(fixture)
	require.NoError(t, err)

	httpClient := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		*sent, *body = r, string(b)
		header := make(http.Header)
		header.Set("Content-Type", contentType)
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})}
	return NewClient(&ClientOptions{ApiKey: "test", HTTPClient: httpClient})
}

func progressUpdatesRequest(stream bool) *responses.Request {
	return &responses.Request{
		Model: "claude-opus-5-5",
		Input: responses.InputUnion{OfString: utils.Ptr("The login test fails after an hour of uptime. Find out why and fix it.")},
		Parameters: responses.Parameters{
			MaxOutputTokens: utils.Ptr(16000),
			Stream:          utils.Ptr(stream),
			Reasoning: &responses.ReasoningParam{
				Effort:  utils.Ptr("high"),
				Display: responses.ReasoningDisplayUpdates,
			},
		},
	}
}

func assertUpdatesRequest(t *testing.T, sent *http.Request, body string) {
	t.Helper()
	assert.Equal(t, anthropic_responses.BetaThinkingDisplayUpdates, sent.Header.Get("anthropic-beta"))
	assert.Contains(t, body, `"thinking":{"type":"adaptive","display":"updates"}`)
}

func assertProgressUpdateOutput(t *testing.T, output []responses.OutputMessageUnion) {
	t.Helper()
	require.Len(t, output, 3)
	assert.False(t, output[0].IsProgressUpdate())
	assert.Equal(t, "EqMBCkYICxIM-reasoning", *output[0].OfReasoning.EncryptedContent)
	// The progress update is a commentary message carrying Claude's signature.
	require.True(t, output[1].IsProgressUpdate())
	update := output[1].OfOutputMessage
	assert.Equal(t, "Confirmed the retry path never refreshes the expired token. Editing auth.py to add the refresh call.",
		(*update.Content)[0].OfOutputText.Text)
	require.NotNil(t, update.ThinkingSignature)
	assert.Equal(t, "Es8CCkYICxIM-update", *update.ThinkingSignature)
	require.NotNil(t, output[2].OfFunctionCall)
	assert.Equal(t, "toolu_01D7FLrfh4GYq7yT1ULFeyMV", output[2].OfFunctionCall.CallID)
}

func TestNewResponses_ProgressUpdates(t *testing.T) {
	var sent *http.Request
	var body string
	client := fakeClient(t, "testdata/progress_updates.json", "application/json", &sent, &body)

	resp, err := client.NewResponses(context.Background(), progressUpdatesRequest(false))
	require.NoError(t, err)

	assertUpdatesRequest(t, sent, body)
	assertProgressUpdateOutput(t, resp.Output)
}

func TestNewStreamingResponses_ProgressUpdates(t *testing.T) {
	var sent *http.Request
	var body string
	client := fakeClient(t, "testdata/progress_updates.sse", "text/event-stream", &sent, &body)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	chunks, err := client.NewStreamingResponses(ctx, progressUpdatesRequest(true))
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

	assertUpdatesRequest(t, sent, body)
	assert.Equal(t, []string{"Confirmed the retry path never refreshes the expired token. Editing auth.py to add the refresh call."}, updates)
	assertProgressUpdateOutput(t, completed)
}
