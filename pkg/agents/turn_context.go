package agents

import (
	"slices"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

// ContextItem is one thing a turn tells the model about where it was sent
// from: the page on screen, the selected text, the channel being edited.
type ContextItem struct {
	// Description names the item. It is the key templates read it by:
	// {{Context.<Description>}}.
	Description string `json:"description"`
	Value       string `json:"value"`
}

// ContextBlock renders items as the block the model reads on the turn's user
// message: one "description: value" line each inside <context></context>. It
// is empty when there is nothing to say.
func ContextBlock(items []ContextItem) string {
	var lines []string
	for _, item := range items {
		switch {
		case item.Description == "" && item.Value == "":
		case item.Description == "":
			lines = append(lines, item.Value)
		default:
			lines = append(lines, item.Description+": "+item.Value)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "<context>\n" + strings.Join(lines, "\n") + "\n</context>"
}

// ContextValues is items by description, as templates read them.
func ContextValues(items []ContextItem) map[string]any {
	values := make(map[string]any, len(items))
	for _, item := range items {
		if item.Description != "" {
			values[item.Description] = item.Value
		}
	}
	return values
}

// TemplateData is what a template reads of a run: {{ForwardedProps.x}},
// {{AppState.x}} and the turn's {{Context.x}}. It is nil when the run has
// none of them; each is empty, not missing, when another is set.
func TemplateData(forwardedProps, appState map[string]any, items []ContextItem) map[string]any {
	if len(forwardedProps) == 0 && len(appState) == 0 && len(items) == 0 {
		return nil
	}
	if forwardedProps == nil {
		forwardedProps = map[string]any{}
	}
	if appState == nil {
		appState = map[string]any{}
	}
	return map[string]any{"ForwardedProps": forwardedProps, "AppState": appState, "Context": ContextValues(items)}
}

// withContextBlock is message with the turn's context appended to its last
// user message. A background result's notice is left without it: it continues
// a turn whose model already read the context. The message handed in is left
// as it was.
func withContextBlock(message history.Message, items []ContextItem) history.Message {
	block := ContextBlock(items)
	if block == "" || message.BackgroundTaskID != "" {
		return message
	}
	text := responses.InputContentUnion{OfInputText: &responses.InputTextContent{Text: block}}
	for i := len(message.Messages) - 1; i >= 0; i-- {
		rendered := message.Messages[i]
		switch {
		case rendered.OfInputMessage != nil && rendered.OfInputMessage.Role == constants.RoleUser:
			turn := *rendered.OfInputMessage
			turn.Content = append(slices.Clone(turn.Content), text)
			rendered.OfInputMessage = &turn
		case rendered.OfEasyInput != nil && rendered.OfEasyInput.Role == constants.RoleUser:
			turn := *rendered.OfEasyInput
			content := slices.Clone(turn.Content.OfInputMessageList)
			if turn.Content.OfString != nil {
				content = responses.InputContent{{OfInputText: &responses.InputTextContent{Text: *turn.Content.OfString}}}
			}
			turn.Content = responses.EasyInputContentUnion{OfInputMessageList: append(content, text)}
			rendered.OfEasyInput = &turn
		default:
			continue
		}
		message.Messages = slices.Clone(message.Messages)
		message.Messages[i] = rendered
		return message
	}
	return message
}
