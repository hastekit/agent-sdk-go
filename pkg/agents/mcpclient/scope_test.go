package mcpclient

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// A connection's headers and env are filled in from the run's scope alone.
func TestConnectionIsTemplatedFromTheScope(t *testing.T) {
	client := newTestClient(t, "https://example.test/mcp",
		withTransport(TransportStreamableHTTP),
		withHeaders(map[string]string{
			"X-Account-Id": "{{Principal.Attributes.tenant}}",
			"X-User":       "{{Principal.ID}}",
			"X-Region":     "{{Principal.Attributes.region}}",
			"X-Thread":     "{{Thread.ID}}",
			"X-Session":    "{{Thread.ConversationID}}",
			"X-Static":     "literal",
		}),
		withEnv(map[string]string{"TENANT": "{{Principal.Attributes.tenant}}", "NS": "{{Namespace}}"}),
	)
	scope := agents.Scope{
		Principal: agents.Principal{ID: "ada@acme.io", Namespace: "amg1-ada", Attributes: map[string]string{"tenant": "amg1"}},
		ThreadID:  "thread", ConversationID: "session",
	}
	conn, err := client.connFor(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"X-Account-Id": "amg1", "X-User": "ada@acme.io", "X-Region": "",
		"X-Thread": "thread", "X-Session": "session", "X-Static": "literal",
	}, conn.Headers)
	require.Equal(t, map[string]string{"TENANT": "amg1", "NS": "amg1-ada"}, conn.Env)

	// The same server, for someone else, is a different connection.
	other, err := client.connFor(t.Context(), agents.Scope{Principal: agents.Principal{Attributes: map[string]string{"tenant": "amg2"}}})
	require.NoError(t, err)
	require.Equal(t, "amg2", other.Headers["X-Account-Id"])
}

// A header or env template that reaches for the run context fails the
// connection, rather than sending the template to the server as written.
func TestConnectionRefusesATemplateOutsideTheScope(t *testing.T) {
	for name, option := range map[string]serverOption{
		"header": withHeaders(map[string]string{"X-Account-Id": "{{Header.X_Account_Id}}"}),
		"env":    withEnv(map[string]string{"TOKEN": "{{github_token}}"}),
	} {
		t.Run(name, func(t *testing.T) {
			client := newTestClient(t, "https://example.test/mcp", withTransport(TransportStreamableHTTP), option)
			_, err := client.connFor(t.Context(), agents.Scope{Principal: agents.Principal{Attributes: map[string]string{"tenant": "amg1"}}})
			require.ErrorContains(t, err, `server "creds" `+name)
			require.ErrorContains(t, err, "not available")

			// Listing reports it the same way.
			_, err = client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Attributes: map[string]string{"tenant": "amg1"}}})
			require.ErrorContains(t, err, "not available")
		})
	}
}

// Per-call metadata reads the turn's typed context as {{Context.x}}; an item
// the turn did not send reads as empty.
func TestMetaReadsTheTurnsContext(t *testing.T) {
	call := &agents.ToolCall{
		Principal: agents.Principal{Attributes: map[string]string{"tenant": "amg1"}},
		Context:   []agents.ContextItem{{Description: "channelId", Value: "ch-1"}},
	}
	meta := resolveMeta(mcp.Meta{
		"x-channel-id":           "{{Context.channelId}}",
		"x-websocket-session-id": "{{Context.sessionId}}",
		"tenant":                 "{{Principal.Attributes.tenant}}",
	}, call.TemplateData())
	require.Equal(t, mcp.Meta{"x-channel-id": "ch-1", "x-websocket-session-id": "", "tenant": "amg1"}, meta)

	// A call with no context at all still resolves, to nothing.
	meta = resolveMeta(mcp.Meta{"x-channel-id": "{{Context.channelId}}"}, (&agents.ToolCall{}).TemplateData())
	require.Equal(t, mcp.Meta{"x-channel-id": ""}, meta)
}
