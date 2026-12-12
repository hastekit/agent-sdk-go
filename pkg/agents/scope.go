package agents

import "maps"

// Scope is who a run acts for and where it runs. It is everything a connection
// to something outside the agent may depend on: an MCP server's headers, env
// and credentials, and a connector or skill store's listing. A run's
// RunContext is not part of it, so a principal and a thread are enough to
// start or resume a run that reaches all of them.
type Scope struct {
	// Principal is who the run acts for.
	Principal Principal `json:"principal,omitzero"`
	// Namespace is the run's storage partition, as the host resolved it.
	Namespace string `json:"namespace,omitempty"`
	// ThreadID names the thread, and ConversationID the conversation it
	// belongs to. They are empty outside a run, as when a UI lists the servers
	// on offer.
	ThreadID       string `json:"thread_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
}

// Scope is the scope of the run in is for.
func (in *AgentInput) Scope() Scope {
	return Scope{Principal: in.Principal, Namespace: in.Namespace, ThreadID: in.ThreadID, ConversationID: in.ConversationID}
}

// Scope is the scope of the run the call belongs to.
func (c *ToolCall) Scope() Scope {
	return Scope{Principal: c.Principal, Namespace: c.Namespace, ThreadID: c.ThreadID, ConversationID: c.ConversationID}
}

// scopePrincipal and scopeThread are what a template sees of a scope.
type scopePrincipal struct {
	ID, Namespace string
	Attributes    map[string]string
}

type scopeThread struct{ ID, ConversationID string }

// TemplateData is what a {{...}} template in a server's headers or env reads:
// {{Principal.ID}}, {{Principal.Namespace}}, {{Principal.Attributes.<key>}}, {{Thread.ID}},
// {{Thread.ConversationID}} and {{Namespace}}. An absent value resolves to the
// empty string.
func (s Scope) TemplateData() map[string]any {
	return s.overlay(nil)
}

// TemplateData is what a template that belongs to one tool call reads, such
// as an MCP server's per-call metadata: the call's scope, over its turn's
// context as {{Context.x}}, its forwarded props as {{ForwardedProps.x}} and
// the app's state as {{AppState.x}}.
func (c *ToolCall) TemplateData() map[string]any {
	data := TemplateData(c.ForwardedProps, c.AppState, c.Context)
	if data == nil {
		// A call without any still reads each as empty.
		data = map[string]any{"ForwardedProps": map[string]any{}, "AppState": map[string]any{}, "Context": map[string]any{}}
	}
	return c.Scope().overlay(data)
}

func (s Scope) overlay(base map[string]any) map[string]any {
	data := make(map[string]any, len(base)+3)
	maps.Copy(data, base)
	attributes := s.Principal.Attributes
	if attributes == nil {
		attributes = map[string]string{}
	}
	data["Principal"] = scopePrincipal{ID: s.Principal.ID, Namespace: s.Principal.Namespace, Attributes: attributes}
	data["Thread"] = scopeThread{ID: s.ThreadID, ConversationID: s.ConversationID}
	data["Namespace"] = s.Namespace
	return data
}
