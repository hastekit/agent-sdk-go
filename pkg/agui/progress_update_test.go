package agui

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func itemDone(item responses.ChunkOutputItemData) *responses.ResponseChunk {
	return &responses.ResponseChunk{
		OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{Item: item},
	}
}

func TestProgressUpdateEvent(t *testing.T) {
	t.Run("commentary message, from OpenAI or Claude", func(t *testing.T) {
		tr := NewTranslator("thread-1", "run-1")
		tr.Start()
		tr.Translate(messageAdded("msg_1"))

		events := tr.Translate(itemDone(responses.ChunkOutputItemData{
			Type: "message", Id: "msg_1", Phase: responses.PhaseCommentary,
			Content: &responses.ChunkOutputItemContent{{OfOutputText: &responses.OutputTextContent{Text: "Checking auth.py."}}},
		}))

		require.Equal(t, []EventType{EventTextMessageEnd, EventCustom}, eventTypes(events))
		assert.Equal(t, ProgressUpdate{MessageID: "msg_1", Text: "Checking auth.py."}, events[1].(*CustomEvent).Value)
	})

	t.Run("ordinary items send none", func(t *testing.T) {
		tr := NewTranslator("thread-1", "run-1")
		tr.Start()
		tr.Translate(reasoningDelta("rs_1", "reasoning summary"))
		tr.Translate(messageAdded("msg_1"))

		reasoning := tr.Translate(itemDone(responses.ChunkOutputItemData{
			Type: "reasoning", Id: "rs_1", Summary: &[]responses.SummaryTextContent{{Text: "reasoning summary"}},
		}))
		final := tr.Translate(itemDone(responses.ChunkOutputItemData{
			Type: "message", Id: "msg_1", Phase: responses.PhaseFinalAnswer,
			Content: &responses.ChunkOutputItemContent{{OfOutputText: &responses.OutputTextContent{Text: "Done."}}},
		}))

		assert.NotContains(t, eventTypes(append(reasoning, final...)), EventCustom)
	})
}
