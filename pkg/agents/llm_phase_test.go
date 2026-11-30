package agents

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

// A provider whose response.completed carries no output leaves the accumulator
// to build the turn from output_item.done; the progress-update label must
// survive that, for both item types that carry it.
func TestReadStreamKeepsPhaseFromOutputItemDone(t *testing.T) {
	stream := make(chan *responses.ResponseChunk, 3)
	stream <- &responses.ResponseChunk{OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{
		Item: responses.ChunkOutputItemData{
			Type: "reasoning", Id: "rs_1", Status: "completed",
			Summary:          &[]responses.SummaryTextContent{{Text: "Found the bug; editing auth.py."}},
			EncryptedContent: utils.Ptr("sig"),
			Phase:            responses.PhaseCommentary,
		},
	}}
	stream <- &responses.ResponseChunk{OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{
		Item: responses.ChunkOutputItemData{
			Type: "message", Id: "msg_1", Status: "completed", Role: constants.RoleAssistant,
			Content:          &responses.ChunkOutputItemContent{{OfOutputText: &responses.OutputTextContent{Text: "Checking the token refresh."}}},
			Phase:            responses.PhaseCommentary,
			ThoughtSignature: utils.Ptr("sig-text"),
		},
	}}
	stream <- completedChunk()
	close(stream)

	got, err := (&Accumulator{}).ReadStream(context.Background(), stream, func(*responses.ResponseChunk) {})
	require.NoError(t, err)
	require.Len(t, got.Output, 2)
	require.True(t, got.Output[0].IsProgressUpdate())
	require.True(t, got.Output[1].IsProgressUpdate())
	// Gemini's text-part signature also has to survive, to be sent back.
	require.NotNil(t, got.Output[1].OfOutputMessage.ThoughtSignature)
	require.Equal(t, "sig-text", *got.Output[1].OfOutputMessage.ThoughtSignature)
}
