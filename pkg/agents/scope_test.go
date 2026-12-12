package agents_test

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

// A run's input and each of its tool calls name the same scope.
func TestInputAndToolCallShareAScope(t *testing.T) {
	want := agents.Scope{
		Principal: agents.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme"}},
		Namespace: "acme-ada", ThreadID: "thread", ConversationID: "session",
	}
	in := &agents.AgentInput{Principal: want.Principal, Namespace: "acme-ada", ThreadID: "thread", ConversationID: "session"}
	call := &agents.ToolCall{Principal: want.Principal, Namespace: "acme-ada", ThreadID: "thread", ConversationID: "session"}
	require.Equal(t, want, in.Scope())
	require.Equal(t, want, call.Scope())
}

func TestScopeTemplateData(t *testing.T) {
	scope := agents.Scope{
		Principal: agents.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme", "region": "eu"}},
		Namespace: "acme-ada", ThreadID: "thread", ConversationID: "session",
	}
	for template, want := range map[string]string{
		"{{Principal.Attributes.tenant}}": "acme",
		"{{Principal.ID}}":                "ada@acme.io",
		"{{Principal.Attributes.region}}": "eu",
		"{{Thread.ID}}":                   "thread",
		"{{Thread.ConversationID}}":       "session",
		"{{Namespace}}":                   "acme-ada",
		// A fact the principal does not have reads as empty.
		"[{{Principal.Attributes.team}}]": "[]",
	} {
		got, err := utils.ResolveTemplate(template, scope.TemplateData())
		require.NoError(t, err, template)
		require.Equal(t, want, got, template)
	}

	// A scope with nothing set still resolves every key.
	got, err := utils.ResolveTemplate("[{{Principal.Attributes.tenant}}{{Principal.Attributes.region}}{{Thread.ID}}{{Namespace}}]", agents.Scope{}.TemplateData())
	require.NoError(t, err)
	require.Equal(t, "[]", got)

	// What a scope does not hold is an error, not a silent blank.
	for _, template := range []string{"{{Header.X_Tenant}}", "{{user}}", "{{Thread.Email}}"} {
		_, err := utils.ResolveTemplate(template, scope.TemplateData())
		require.Error(t, err, template)
	}
}

// Per-call templates see the turn's context, the forwarded props and the
// app's state, each under its own name, beside the scope.
func TestToolCallTemplateData(t *testing.T) {
	call := &agents.ToolCall{
		Principal: agents.Principal{Attributes: map[string]string{"tenant": "acme"}}, ThreadID: "thread",
		Context:        []agents.ContextItem{{Description: "channelId", Value: "ch-1"}},
		ForwardedProps: map[string]any{"run_id": "run-1", "Thread": map[string]any{"ID": "spoofed"}},
		AppState:       map[string]any{"selected": "asset-7"},
	}
	data := call.TemplateData()
	require.Equal(t, "run-1/ch-1/asset-7/acme/thread/", utils.TryAndParseAsTemplate("{{ForwardedProps.run_id}}/{{Context.channelId}}/{{AppState.selected}}/{{Principal.Attributes.tenant}}/{{Thread.ID}}/{{Namespace}}", data))

	// A call with none of them still has each, empty, for templates to read.
	empty := (&agents.ToolCall{ThreadID: "thread"}).TemplateData()
	for _, key := range []string{"ForwardedProps", "AppState", "Context"} {
		require.Equal(t, map[string]any{}, empty[key], key)
	}
}
