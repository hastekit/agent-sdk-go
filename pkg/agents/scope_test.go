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
		Principal: agents.Principal{"tenant": "acme", "user": "ada@acme.io"},
		Namespace: "acme-ada", ThreadID: "thread", SessionID: "session",
	}
	in := &agents.AgentInput{Principal: want.Principal, Namespace: "acme-ada", ThreadID: "thread", SessionID: "session", RunContext: map[string]any{"x": 1}}
	call := &agents.ToolCall{Principal: want.Principal, Namespace: "acme-ada", ThreadID: "thread", SessionID: "session", RunContext: map[string]any{"x": 1}}
	require.Equal(t, want, in.Scope())
	require.Equal(t, want, call.Scope())
}

func TestScopeTemplateData(t *testing.T) {
	scope := agents.Scope{
		Principal: agents.Principal{"tenant": "acme", "user": "ada@acme.io", "region": "eu"},
		Namespace: "acme-ada", ThreadID: "thread", SessionID: "session",
	}
	for template, want := range map[string]string{
		"{{Principal.tenant}}": "acme",
		"{{Principal.user}}":   "ada@acme.io",
		"{{Principal.region}}": "eu",
		"{{Thread.ID}}":        "thread",
		"{{Thread.SessionID}}": "session",
		"{{Namespace}}":        "acme-ada",
		// A fact the principal does not have reads as empty.
		"[{{Principal.team}}]": "[]",
	} {
		got, err := utils.ResolveTemplate(template, scope.TemplateData())
		require.NoError(t, err, template)
		require.Equal(t, want, got, template)
	}

	// A scope with nothing set still resolves every key.
	got, err := utils.ResolveTemplate("[{{Principal.tenant}}{{Principal.region}}{{Thread.ID}}{{Namespace}}]", agents.Scope{}.TemplateData())
	require.NoError(t, err)
	require.Equal(t, "[]", got)

	// What a scope does not hold is an error, not a silent blank.
	for _, template := range []string{"{{Header.X_Tenant}}", "{{user}}", "{{Thread.Email}}"} {
		_, err := utils.ResolveTemplate(template, scope.TemplateData())
		require.Error(t, err, template)
	}
}

// Per-call templates see the run context too, and the scope's keys win.
func TestScopeCallTemplateData(t *testing.T) {
	scope := agents.Scope{Principal: agents.Principal{"tenant": "acme"}, ThreadID: "thread"}
	runContext := map[string]any{
		"run_id":    "run-1",
		"Principal": map[string]any{"tenant": "spoofed"},
		"Thread":    map[string]any{"ID": "spoofed"},
		"Namespace": "spoofed",
	}
	data := scope.CallTemplateData(runContext)
	require.Equal(t, "run-1/acme/thread/", utils.TryAndParseAsTemplate("{{run_id}}/{{Principal.tenant}}/{{Thread.ID}}/{{Namespace}}", data))
	require.Equal(t, "spoofed", runContext["Namespace"], "the run context is left as it was")
}
