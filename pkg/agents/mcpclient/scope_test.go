package mcpclient

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/stretchr/testify/require"
)

// A connection's headers and env are filled in from the run's scope alone.
func TestConnectionIsTemplatedFromTheScope(t *testing.T) {
	client := newTestClient(t, "https://example.test/mcp",
		withTransport(TransportStreamableHTTP),
		withHeaders(map[string]string{
			"X-Account-Id": "{{Principal.tenant}}",
			"X-User":       "{{Principal.user}}",
			"X-Region":     "{{Principal.region}}",
			"X-Thread":     "{{Thread.ID}}",
			"X-Session":    "{{Thread.SessionID}}",
			"X-Static":     "literal",
		}),
		withEnv(map[string]string{"TENANT": "{{Principal.tenant}}", "NS": "{{Namespace}}"}),
	)
	scope := agents.Scope{
		Principal: agents.Principal{"tenant": "amg1", "user": "ada@acme.io"},
		Namespace: "amg1-ada", ThreadID: "thread", SessionID: "session",
	}
	conn, err := client.connFor(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"X-Account-Id": "amg1", "X-User": "ada@acme.io", "X-Region": "",
		"X-Thread": "thread", "X-Session": "session", "X-Static": "literal",
	}, conn.Headers)
	require.Equal(t, map[string]string{"TENANT": "amg1", "NS": "amg1-ada"}, conn.Env)

	// The same server, for someone else, is a different connection.
	other, err := client.connFor(t.Context(), agents.Scope{Principal: agents.Principal{"tenant": "amg2"}})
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
			_, err := client.connFor(t.Context(), agents.Scope{Principal: agents.Principal{"tenant": "amg1"}})
			require.ErrorContains(t, err, `server "creds" `+name)
			require.ErrorContains(t, err, "not available")

			// Listing reports it the same way.
			_, err = client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{"tenant": "amg1"}})
			require.ErrorContains(t, err, "not available")
		})
	}
}
