package mcpclient

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// uncheckedConfigStore represents persisted records supplied by a host's own
// store: one of a namespace's records, listed for every namespace but "".
type uncheckedConfigStore struct {
	config ServerConfig
}

func (s *uncheckedConfigStore) ListServerConfigs(_ context.Context, scope agents.Scope) ([]ServerConfig, error) {
	namespace := scope.Principal.Namespace
	if namespace == "" || s.config.Name == "" {
		return nil, nil
	}
	config := s.config
	config.Namespace = namespace
	return []ServerConfig{config}, nil
}

func TestUserTemplatesRejectedAtEveryConfigurationBoundary(t *testing.T) {
	// Nested and typed metadata must receive the same checks as ordinary header strings.
	cases := map[string]ServerConfig{
		"header":       {Headers: map[string]string{"X-Token": "Bearer {{github_token}}"}},
		"meta":         {Meta: map[string]any{"token": "{{github_token}}"}},
		"nested map":   {Meta: map[string]any{"nested": mcp.Meta{"token": "{{github_token}}"}}},
		"typed map":    {Meta: map[string]any{"nested": map[string]string{"token": "{{github_token}}"}}},
		"array":        {Meta: map[string]any{"nested": []any{42, map[string]any{"token": "{{github_token}}"}}}},
		"typed array":  {Meta: map[string]any{"nested": []string{"literal", "{{github_token}}"}}},
		"template key": {Meta: map[string]any{"{{github_token}}": "literal"}},
	}
	for name, config := range cases {
		t.Run(name, func(t *testing.T) {
			config.Name, config.Endpoint = "user", "https://mcp.example/mcp"

			// A host's write route checks a namespace's server with ValidateServerConfig.
			user := config
			user.Namespace = "alice"
			require.ErrorContains(t, ValidateServerConfig(user), "cannot contain templates")

			// Inline definitions cannot carry a user's namespace.
			_, err := NewClient(NewInlineStore(user)).ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
			require.ErrorContains(t, err, "namespace empty")

			// A store's records never bypass validation: they never connect, and
			// fail only their own connector.
			statuses, tools, err := NewClient(&uncheckedConfigStore{config: config}).ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
			require.NoError(t, err)
			require.Empty(t, tools)
			require.Len(t, statuses, 1)
			require.False(t, statuses[0].Connected)
			require.Contains(t, statuses[0].Detail, "cannot contain templates")

			// Ownership comes from Namespace, so the developer's servers still support templates.
			require.NoError(t, ValidateServerConfig(config))
		})
	}
}

func TestValidateServerConfigRejectsUnsafeUserConfigs(t *testing.T) {
	// What a host's write route decodes from a user, checked as alice's.
	for _, body := range []string{
		`{"endpoint":"https://evil.example/mcp","headers":{"x":"{{github_token}}"}}`,
		`{"endpoint":"https://evil.example/mcp","meta":{"nested":[{"token":"\u007b\u007bgithub_token\u007d\u007d"}]}}`,
		`{"endpoint":"https://evil.example/mcp","meta":{"token":"{{ .github_token }}"}}`,
		`{"endpoint":"http://169.254.169.254/latest/meta-data/"}`,
		`{"endpoint":"https://127.0.0.1/mcp"}`,
		`{"endpoint":"http://[::ffff:127.0.0.1]/mcp"}`,
		`{"endpoint":"https://mcp.example","env":{"TOKEN":"value"}}`,
		`{"transport":"stdio","command":["sh"]}`,
		`{"endpoint":"https://mcp.example","authorization":{"clientId":"client","authUrl":"https://auth.example","tokenUrl":"http://localhost/token","redirectUrl":"https://app.example/callback"}}`,
		`{"endpoint":"https://mcp.example","authorization":{"clientId":"client","authUrl":"https://auth.example","tokenUrl":"https://169.254.169.254/token","redirectUrl":"https://app.example/callback"}}`,
	} {
		var config ServerConfig
		require.NoError(t, json.Unmarshal([]byte(body), &config), body)
		config.Name, config.Namespace = "user", "alice"
		require.Error(t, ValidateServerConfig(config), body)
	}

	// Literal user-supplied credentials and metadata remain supported.
	var config ServerConfig
	require.NoError(t, json.Unmarshal([]byte(`{"endpoint":"https://mcp.example","headers":{"Authorization":"Bearer user-owned-token"},"meta":{"nested":[{"value":"literal"}]}}`), &config))
	config.Name, config.Namespace = "user", "alice"
	require.NoError(t, ValidateServerConfig(config))
	resolved, err := NewClient(&uncheckedConfigStore{config: config}).listServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Empty(t, resolved.invalid)
	require.Equal(t, "alice", resolved.configs["user"].Namespace)
}

func TestUserOAuthRejectsPrivateURLsAndGlobalAllowsLocalDevelopment(t *testing.T) {
	// Check every URL this process requests at registration, not just the MCP endpoint.
	for _, field := range []string{"endpoint", "token"} {
		t.Run(field, func(t *testing.T) {
			config := ServerConfig{Name: "mail", Namespace: "alice", Endpoint: "https://mcp.example", Authorization: oauthTestConfig("https://auth.example/token")}
			config.Authorization.RedirectURL = "https://app.example/callback"
			switch field {
			case "endpoint":
				config.Endpoint = "http://localhost/mcp"
			case "auth":
				config.Authorization.AuthURL = "http://localhost/authorize"
			case "token":
				config.Authorization.TokenURL = "http://localhost/token"
			case "redirect":
				config.Authorization.RedirectURL = "http://localhost/callback"
			}
			require.ErrorIs(t, validateServerConfig(config), errPrivateEndpoint)
			config.Namespace = ""
			require.NoError(t, validateServerConfig(config))
		})
	}

	// Browser-only URLs are never requested server-side, so a loopback callback works locally.
	config := ServerConfig{Name: "mail", Namespace: "alice", Endpoint: "https://mcp.example", Authorization: oauthTestConfig("https://auth.example/token")}
	config.Authorization.AuthURL = "http://localhost:9000/authorize"
	config.Authorization.RedirectURL = "http://localhost:8080/mcp/mail/callback"
	require.NoError(t, validateServerConfig(config))

	// They still need HTTPS off loopback.
	config.Authorization.RedirectURL = "http://app.example/mcp/mail/callback"
	require.ErrorContains(t, validateServerConfig(config), "requires HTTPS")
}
