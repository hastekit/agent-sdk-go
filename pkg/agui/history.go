package agui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// contextBlockRE matches a <context>...</context> block (the grounding
// context the agent renders onto a turn's user message; see agents.ContextBlock).
// These are model-facing scaffolding, not authored content, so they are
// stripped back out when a thread is rehydrated for a client.
var contextBlockRE = regexp.MustCompile(`(?s)\s*<context>.*?</context>\s*`)

// stripContextBlocks removes any injected <context></context> blocks
// from a message's text, collapsing the surrounding whitespace.
func stripContextBlocks(s string) string {
	return strings.TrimSpace(contextBlockRE.ReplaceAllString(s, "\n"))
}

// HistoryToMessages flattens stored conversation rows (one per turn,
// each carrying sender-attributed bundles of SDK messages) into the
// flat AG-UI message list clients hydrate a chat from when resuming
// a thread.
//
// Conversions:
//   - user/system/developer input messages → AG-UI user/system/developer
//   - assistant output messages with text   → AG-UI assistant
//   - function calls → toolCalls[] on the preceding assistant message
//     when it has no text (a tool-call-only turn), otherwise a fresh
//     assistant carrier message — mirrors how AG-UI clients nest them
//   - function call outputs → AG-UI role="tool" messages
//   - reasoning → AG-UI role="reasoning" messages carrying the joined
//     summary text (and any encrypted content) so the reasoning panel
//     rehydrates the same way it rendered live; empty reasoning items
//     (no summary) are skipped
//   - assistant and reasoning messages from a model reply carry the model
//     that wrote it as metadata.provider and metadata.model
//   - user, assistant and tool messages carry their bundle's time as
//     metadata.createdAt, null when the bundle was stored without one (so a
//     client can tell a stored message from one it only saw live)
//   - an input message stored without an id of its own gets the one the
//     run's stream announced it under, so a client holding both shows it once
//   - bundles carrying a background task's result are skipped whole:
//     they are a synthetic user turn addressed to the model
//   - approval responses and other variants are skipped — hydration is
//     best-effort; the agent's next LLM call loads the authoritative
//     history server-side anyway
func HistoryToMessages(rows []history.ConversationMessage) []Message {
	out := []Message{}

	// uniq returns a non-empty id unique within this message list.
	// CopilotKit keys messages by id, and the SDK can store a
	// function_call and its function_call_output under the same id —
	// emitting both verbatim would collide and the chat would drop one
	// (the tool call/result wouldn't render). Regenerate on collision.
	seen := map[string]bool{}
	var runID string
	var ordinal int
	uniq := func(id string) string {
		ordinal++
		if id == "" || seen[id] {
			id = "m_" + uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("%s:%d:%s", runID, ordinal, id))).String()
		}
		seen[id] = true
		return id
	}

	for _, row := range rows {
		runID, ordinal = row.RunID, 0
		rowStart := len(out)
		for _, bundle := range row.Messages {
			// A task's result arrives as a user turn because that is the only
			// shape a provider will take it in — the call that started the
			// task was answered when the tool returned. It is addressed to the
			// model, not written by anyone, so showing it would put words in
			// the user's mouth. What the user should see is the assistant's
			// reply to it, which is an ordinary turn and stays.
			if bundle.BackgroundTaskID != "" {
				continue
			}
			// A summary stands in for turns the model no longer sees. It
			// reaches this view only from adapters without a transcript
			// reader, and like a task result it is addressed to the model,
			// so it is not shown as something the user said.
			if history.IsSummaryMessage(bundle) {
				continue
			}
			bundleStart := len(out)
			for i, msg := range bundle.Messages {
				switch {
				case msg.OfEasyInput != nil:
					m := msg.OfEasyInput
					text := stripContextBlocks(easyInputText(m.Content))
					parts := historyContentParts(m.Content.OfInputMessageList)
					if text == "" && parts == nil {
						continue
					}
					out = append(out, Message{
						ID:           uniq(agents.InputMessageID(bundle, i, m.ID)),
						Role:         roleOrUser(string(m.Role)),
						Content:      text,
						ContentParts: parts,
					})

				case msg.OfInputMessage != nil:
					m := msg.OfInputMessage
					text := stripContextBlocks(inputContentText(m.Content))
					parts := historyContentParts(m.Content)
					if text == "" && parts == nil {
						continue
					}
					out = append(out, Message{
						ID:           uniq(agents.InputMessageID(bundle, i, m.ID)),
						Role:         roleOrUser(string(m.Role)),
						Content:      text,
						ContentParts: parts,
					})

				case msg.OfOutputMessage != nil:
					m := msg.OfOutputMessage
					text := outputContentText(m.Content)
					if text == "" {
						continue
					}
					out = append(out, Message{
						ID:      uniq(m.ID),
						Role:    RoleAssistant,
						Content: text,
					})

				case msg.OfFunctionCall != nil:
					m := msg.OfFunctionCall
					tc := ToolCall{
						ID:   m.CallID,
						Type: "function",
						Function: ToolCallFunction{
							Name:      m.Name,
							Arguments: m.Arguments,
						},
					}
					// Coalesce onto the previous assistant message when
					// it's a tool-call-only carrier; otherwise emit a
					// fresh one.
					if n := len(out); n > rowStart && out[n-1].Role == RoleAssistant && out[n-1].Content == "" {
						out[n-1].ToolCalls = append(out[n-1].ToolCalls, tc)
					} else {
						out = append(out, Message{
							ID:        uniq(m.ID),
							Role:      RoleAssistant,
							ToolCalls: []ToolCall{tc},
						})
					}

				case msg.OfFunctionCallOutput != nil:
					m := msg.OfFunctionCallOutput
					out = append(out, Message{
						ID:         uniq(m.ID),
						Role:       RoleTool,
						ToolCallID: m.CallID,
						Content:    functionOutputText(m.Output),
					})

				case msg.OfReasoning != nil:
					// The live stream renders reasoning from the
					// REASONING_MESSAGE_* events; on reload we rehydrate it
					// as a standalone role="reasoning" message (AG-UI's
					// reasoning message shape) carrying the joined summary.
					// Skip empty reasoning items — nothing to show, and the
					// live stream drops those too.
					m := msg.OfReasoning
					text := reasoningSummaryText(m.Summary)
					enc := ""
					if m.EncryptedContent != nil {
						enc = *m.EncryptedContent
					}
					if text == "" && enc == "" {
						continue
					}
					out = append(out, Message{
						ID:             uniq(m.ID),
						Role:           RoleReasoning,
						Content:        text,
						EncryptedValue: enc,
					})

				case msg.OfImageGenerationCall != nil:
					// Generated-image history stores an application-owned
					// reference in Result. Render its authorized attachment
					// URL; live raw chunks still render their data URL.
					m := msg.OfImageGenerationCall
					if m.Result == "" {
						continue
					}
					markdown := imageMarkdown(m.Result, m.OutputFormat)
					if markdown == "" {
						continue
					}
					out = append(out, Message{
						ID:      uniq(m.ID),
						Role:    RoleAssistant,
						Content: markdown,
					})
				}
			}
			stampCreatedAt(out[bundleStart:], bundle)
			stampGeneration(out[bundleStart:], bundle)
		}
	}
	return out
}

func roleOrUser(role string) Role {
	switch Role(strings.ToLower(role)) {
	case RoleUser, RoleSystem, RoleDeveloper, RoleAssistant:
		return Role(strings.ToLower(role))
	default:
		return RoleUser
	}
}

func easyInputText(content responses.EasyInputContentUnion) string {
	if content.OfString != nil {
		return *content.OfString
	}
	return inputContentText(content.OfInputMessageList)
}

func inputContentText(content responses.InputContent) string {
	parts := []string{}
	for _, c := range content {
		// File persistence round-trips an assistant OutputMessage into
		// the EasyInput arm, where its text content lands under
		// OfOutputText rather than OfInputText. Read both so assistant
		// turns aren't dropped.
		switch {
		case c.OfInputText != nil && c.OfInputText.Text != "":
			parts = append(parts, c.OfInputText.Text)
		case c.OfOutputText != nil && c.OfOutputText.Text != "":
			parts = append(parts, c.OfOutputText.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func outputContentText(content *responses.OutputContent) string {
	if content == nil {
		return ""
	}
	parts := []string{}
	for _, c := range *content {
		if c.OfOutputText != nil && c.OfOutputText.Text != "" {
			parts = append(parts, c.OfOutputText.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// reasoningSummaryText joins a reasoning item's summary parts into the
// single string a role="reasoning" message carries. Mirrors how the live
// stream concatenates summary deltas into one reasoning block.
func reasoningSummaryText(summary []responses.SummaryTextContent) string {
	parts := []string{}
	for _, s := range summary {
		if s.Text != "" {
			parts = append(parts, s.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func functionOutputText(output responses.FunctionCallOutputContentUnion) string {
	if output.OfString != nil {
		return *output.OfString
	}
	if output.OfList != nil {
		if b, err := json.Marshal(output.OfList); err == nil {
			return string(b)
		}
	}
	return ""
}

// stampGeneration records the model that wrote a generated bundle on the
// assistant and reasoning messages built from it, as metadata.provider and
// metadata.model.
func stampGeneration(msgs []Message, bundle history.Message) {
	g := bundle.Generation
	if g == nil {
		return
	}
	for i := range msgs {
		if msgs[i].Role != RoleAssistant && msgs[i].Role != RoleReasoning {
			continue
		}
		if msgs[i].Metadata == nil {
			msgs[i].Metadata = map[string]any{}
		}
		msgs[i].Metadata["provider"] = g.Provider
		msgs[i].Metadata["model"] = g.Model
	}
}

// stampCreatedAt records the stored bundle's time on the user, assistant and
// tool messages built from it, as metadata.createdAt: RFC 3339, or null when
// the bundle was stored without a time.
func stampCreatedAt(msgs []Message, bundle history.Message) {
	var createdAt any
	if !bundle.CreatedAt.IsZero() {
		createdAt = bundle.CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	for i := range msgs {
		if msgs[i].Role != RoleUser && msgs[i].Role != RoleAssistant && msgs[i].Role != RoleTool {
			continue
		}
		if msgs[i].Metadata == nil {
			msgs[i].Metadata = map[string]any{}
		}
		msgs[i].Metadata["createdAt"] = createdAt
	}
}
