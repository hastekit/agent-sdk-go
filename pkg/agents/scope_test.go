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
	in := &agents.AgentInput{Principal: want.Principal, Namespace: "acme-ada", ThreadID: "thread", ConversationID: "session", RunContext: map[string]any{"x": 1}}
	call := &agents.ToolCall{Principal: want.Principal, Namespace: "acme-ada", ThreadID: "thread", ConversationID: "session", RunContext: map[string]any{"x": 1}}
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

// Per-call templates see the turn's context and the run context too, and the
// scope's keys win.
func TestToolCallTemplateData(t *testing.T) {
	call := &agents.ToolCall{
		Principal: agents.Principal{Attributes: map[string]string{"tenant": "acme"}}, ThreadID: "thread",
		Context: []agents.ContextItem{{Description: "channelId", Value: "ch-1"}},
		RunContext: map[string]any{
			"run_id":    "run-1",
			"Context":   map[string]any{"channelId": "from the run context"},
			"Principal": map[string]any{"tenant": "spoofed"},
			"Thread":    map[string]any{"ID": "spoofed"},
			"Namespace": "spoofed",
		},
	}
	data := call.TemplateData()
	require.Equal(t, "run-1/ch-1/acme/thread/", utils.TryAndParseAsTemplate("{{run_id}}/{{Context.channelId}}/{{Principal.Attributes.tenant}}/{{Thread.ID}}/{{Namespace}}", data))
	require.Equal(t, "spoofed", call.RunContext["Namespace"], "the run context is left as it was")

	// A call without a typed context reads whatever its run context carries.
	call.Context = nil
	require.Equal(t, "from the run context", utils.TryAndParseAsTemplate("{{Context.channelId}}", call.TemplateData()))
}
