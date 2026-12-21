package agents

import (
	"fmt"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents/attachments"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// publishInputMessages announces the turns a run has taken in.
//
// Without it the stream carries only the agent's half of the conversation, and
// a client that joins a run in flight — or rejoins one it dropped — replays a
// transcript of answers with the questions missing. The client that sent the
// turn already has it and treats the echo as an acknowledgement; every other
// client is hearing it for the first time.
//
// Called at the point the run takes the message in rather than when it
// arrives, so a turn sent mid-run lands between the two model calls it
// actually arrived between.
func publishInputMessages(publish func(*responses.ResponseChunk), bundles ...history.Message) {
	if publish == nil {
		return
	}
	for _, bundle := range bundles {
		// A background task's result is delivered as a user turn because that
		// is the only shape a provider takes it in, but nobody wrote it — the
		// same reason it is kept out of a rehydrated transcript.
		if bundle.BackgroundTaskID != "" {
			continue
		}
		for i, msg := range bundle.Messages {
			id, role, text := inputMessageText(msg)
			parts := inputMessageReferences(msg)
			if text == "" && len(parts) == 0 {
				continue
			}
			if id = InputMessageID(bundle, i, id); id == "" {
				continue
			}
			publish(&responses.ResponseChunk{
				OfInputMessage: &responses.ChunkInputMessage[constants.ChunkTypeInputMessage]{
					MessageID:    id,
					Role:         role,
					Content:      text,
					ContentParts: parts,
					SenderID:     bundle.SenderID,
				},
			})
		}
	}
}

// InputMessageID is the id clients know bundle's i-th message by, on the stream
// and in the stored transcript alike; empty when neither has an id.
func InputMessageID(bundle history.Message, i int, own string) string {
	if own != "" || bundle.ID == "" {
		return own
	}
	return fmt.Sprintf("%s#%d", bundle.ID, i)
}

// inputMessageText flattens an authored turn to id, role and text.
//
// Only the two arms a person's turn arrives in are read. Everything else in
// the union — a tool's output, an interrupt resolution, the model's own reply
// coming back round — is either not authored or already has its own place in
// the stream, and reporting it again would double it.
func inputMessageText(msg responses.InputMessageUnion) (id, role, text string) {
	switch {
	case msg.OfInputMessage != nil:
		m := msg.OfInputMessage
		return m.ID, string(m.Role), inputContentText(m.Content)
	case msg.OfEasyInput != nil:
		m := msg.OfEasyInput
		if m.Content.OfString != nil {
			return m.ID, string(m.Role), *m.Content.OfString
		}
		return m.ID, string(m.Role), inputContentText(m.Content.OfInputMessageList)
	}
	return "", "", ""
}

func inputContentText(content responses.InputContent) string {
	parts := make([]string, 0, len(content))
	for _, c := range content {
		if c.OfInputText != nil && c.OfInputText.Text != "" {
			parts = append(parts, c.OfInputText.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// Announce only owned references, never inline bytes or provider URLs.
func inputMessageReferences(msg responses.InputMessageUnion) responses.InputContent {
	var content responses.InputContent
	if msg.OfInputMessage != nil {
		content = msg.OfInputMessage.Content
	}
	if msg.OfEasyInput != nil {
		content = msg.OfEasyInput.Content.OfInputMessageList
	}
	var out responses.InputContent
	hasRef := false
	for _, c := range content {
		switch {
		case c.OfInputText != nil:
			out = append(out, responses.InputContentUnion{OfInputText: c.OfInputText})
		case c.OfInputImage != nil && c.OfInputImage.FileID != nil && attachments.IsFileID(*c.OfInputImage.FileID):
			hasRef = true
			out = append(out, responses.InputContentUnion{OfInputImage: &responses.InputImageContent{FileID: c.OfInputImage.FileID, Detail: c.OfInputImage.Detail}})
		case c.OfInputFile != nil && c.OfInputFile.FileID != nil && attachments.IsFileID(*c.OfInputFile.FileID):
			hasRef = true
			out = append(out, responses.InputContentUnion{OfInputFile: &responses.InputFileContent{FileID: c.OfInputFile.FileID, FileName: c.OfInputFile.FileName}})
		}
	}
	if !hasRef {
		return nil
	}
	return out
}
