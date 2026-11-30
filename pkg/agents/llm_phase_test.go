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
// to build the turn from output_item.done; a progress update's phase and its
// provider signature must survive that.
func TestReadStreamKeepsPhaseFromOutputItemDone(t *testing.T) {
	stream := make(chan *responses.ResponseChunk, 3)
	stream <- &responses.ResponseChunk{OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{
		Item: responses.ChunkOutputItemData{
			Type: "message", Id: "msg_0", Status: "completed", Role: constants.RoleAssistant,
			Content:           &responses.ChunkOutputItemContent{{OfOutputText: &responses.OutputTextContent{Text: "Found the bug; editing auth.py."}}},
			Phase:             responses.PhaseCommentary,
			ThinkingSignature: utils.Ptr("sig-claude"),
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
	// Claude's signature has to survive, to send the update back as its
	// thinking block.
	require.NotNil(t, got.Output[0].OfOutputMessage.ThinkingSignature)
	require.Equal(t, "sig-claude", *got.Output[0].OfOutputMessage.ThinkingSignature)
	// Gemini's text-part signature also has to survive, to be sent back.
	require.NotNil(t, got.Output[1].OfOutputMessage.ThoughtSignature)
	require.Equal(t, "sig-text", *got.Output[1].OfOutputMessage.ThoughtSignature)
}

func TestAgentOutputTextLeavesOutProgressUpdates(t *testing.T) {
	msg := func(text string, phase responses.Phase) responses.InputMessageUnion {
		return responses.InputMessageUnion{OfOutputMessage: &responses.OutputMessage{
			Role: constants.RoleAssistant, Phase: phase,
			Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: text}}},
		}}
	}
	out := &AgentOutput{Output: []responses.InputMessageUnion{
		msg("Checking auth.py. ", responses.PhaseCommentary),
		msg("Fixed: ", ""),
		msg("the token now refreshes.", responses.PhaseFinalAnswer),
	}}

	require.Equal(t, "Fixed: the token now refreshes.", out.Text())
}
