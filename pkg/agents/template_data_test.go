package agents_test

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

func TestPrincipalTemplateData(t *testing.T) {
	who := agents.Principal{ID: "ada@acme.io", Namespace: "acme-ada", Attributes: map[string]string{"tenant": "acme", "region": "eu"}}
	for template, want := range map[string]string{
		"{{Principal.Attributes.tenant}}": "acme",
		"{{Principal.ID}}":                "ada@acme.io",
		"{{Principal.Attributes.region}}": "eu",
		"{{Principal.Namespace}}":         "acme-ada",
		"{{Namespace}}":                   "acme-ada",
		// A fact the principal does not have reads as empty.
		"[{{Principal.Attributes.team}}]": "[]",
	} {
		got, err := utils.ResolveTemplate(template, agents.PrincipalTemplateData(who))
		require.NoError(t, err, template)
		require.Equal(t, want, got, template)
	}

	// A principal with nothing set still resolves every key.
	got, err := utils.ResolveTemplate("[{{Principal.ID}}{{Principal.Attributes.tenant}}{{Namespace}}]", agents.PrincipalTemplateData(agents.Principal{}))
	require.NoError(t, err)
	require.Equal(t, "[]", got)

	// What a principal does not hold is an error, not a silent blank. A
	// connection belongs to who it is for, so no thread is offered.
	for _, template := range []string{"{{Header.X_Tenant}}", "{{user}}", "{{Thread.ID}}", "{{Thread.ConversationID}}"} {
		_, err := utils.ResolveTemplate(template, agents.PrincipalTemplateData(who))
		require.Error(t, err, template)
	}
}

// Per-call templates see the call's thread, the turn's context, the
// forwarded props and the app's state, each under its own name, beside the
// principal.
func TestToolCallTemplateData(t *testing.T) {
	call := &agents.ToolCall{
		Principal: agents.Principal{Namespace: "acme-ada", Attributes: map[string]string{"tenant": "acme"}}, ThreadID: "thread", ConversationID: "session",
		Context:        []agents.ContextItem{{Description: "channelId", Value: "ch-1"}},
		ForwardedProps: map[string]any{"run_id": "run-1", "Principal": map[string]any{"ID": "spoofed"}},
		AppState:       map[string]any{"selected": "asset-7"},
	}
	data := call.TemplateData()
	require.Equal(t, "run-1/ch-1/asset-7/acme//acme-ada/thread/session", utils.TryAndParseAsTemplate("{{ForwardedProps.run_id}}/{{Context.channelId}}/{{AppState.selected}}/{{Principal.Attributes.tenant}}/{{Principal.ID}}/{{Namespace}}/{{Thread.ID}}/{{Thread.ConversationID}}", data))

	// A call with none of them still has each, empty, for templates to read.
	empty := (&agents.ToolCall{ThreadID: "thread"}).TemplateData()
	for _, key := range []string{"ForwardedProps", "AppState", "Context"} {
		require.Equal(t, map[string]any{}, empty[key], key)
	}
}
