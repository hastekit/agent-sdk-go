package agents

import "maps"

// principalTemplate is what a template sees of a principal.
type principalTemplate struct {
	ID, Namespace string
	Attributes    map[string]string
}

// PrincipalTemplateData is what a {{...}} template in an MCP server's headers
// or env reads: {{Principal.ID}}, {{Principal.Namespace}},
// {{Principal.Attributes.<key>}} and {{Namespace}}, which is
// {{Principal.Namespace}} by a shorter name. An absent value resolves to the
// empty string. Nothing of a run's thread is offered: a connection belongs to
// who it is for, not to a conversation.
func PrincipalTemplateData(who Principal) map[string]any {
	return overlayPrincipal(nil, who)
}

// threadTemplate is what a per-call template sees of the call's thread.
type threadTemplate struct{ ID, ConversationID string }

// TemplateData is what a template that belongs to one tool call reads, such
// as an MCP server's per-call metadata: the call's principal, its thread as
// {{Thread.ID}} and {{Thread.ConversationID}}, its turn's context as
// {{Context.x}}, its forwarded props as {{ForwardedProps.x}} and the app's
// state as {{AppState.x}}. The thread is offered here because a call runs in
// one; a connection's headers and env (PrincipalTemplateData) never see it.
func (c *ToolCall) TemplateData() map[string]any {
	data := TemplateData(c.ForwardedProps, c.AppState, c.Context)
	if data == nil {
		// A call without any still reads each as empty.
		data = map[string]any{"ForwardedProps": map[string]any{}, "AppState": map[string]any{}, "Context": map[string]any{}}
	}
	data = overlayPrincipal(data, c.Principal)
	data["Thread"] = threadTemplate{ID: c.ThreadID, ConversationID: c.ConversationID}
	return data
}

func overlayPrincipal(base map[string]any, who Principal) map[string]any {
	data := make(map[string]any, len(base)+2)
	maps.Copy(data, base)
	attributes := who.Attributes
	if attributes == nil {
		attributes = map[string]string{}
	}
	data["Principal"] = principalTemplate{ID: who.ID, Namespace: who.Namespace, Attributes: attributes}
	data["Namespace"] = who.Namespace
	return data
}
