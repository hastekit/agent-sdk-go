package agents

import (
	"maps"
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

// TemplateData is runContext with items readable as {{Context.x}}. Items, when
// there are any, replace a "Context" the run context carries itself.
func TemplateData(runContext map[string]any, items []ContextItem) map[string]any {
	if len(items) == 0 {
		return runContext
	}
	data := make(map[string]any, len(runContext)+1)
	maps.Copy(data, runContext)
	data["Context"] = ContextValues(items)
	return data
}

// turnContext is the context the run's tool calls carry: its own turn's, or
// the one it inherited from the turn that started it.
func (in *AgentInput) turnContext() []ContextItem {
	if len(in.Context) > 0 {
		return in.Context
	}
	return in.InheritedContext
}

// withContextBlock is message with the turn's context appended to its last
// user message. The message handed in is left as it was.
func withContextBlock(message history.Message, items []ContextItem) history.Message {
	block := ContextBlock(items)
	if block == "" {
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
