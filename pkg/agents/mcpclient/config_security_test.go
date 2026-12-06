package mcpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// uncheckedConfigStore represents persisted records supplied by an application
// adapter: one user record, listed for every namespace but SystemNamespace.
type uncheckedConfigStore struct {
	config ServerConfig
	writes int
}

func (s *uncheckedConfigStore) ListServerConfigs(_ context.Context, namespace string, _ map[string]any) ([]ServerConfig, error) {
	if namespace == SystemNamespace || s.config.Name == "" {
		return nil, nil
	}
	return []ServerConfig{s.config}, nil
}

func (s *uncheckedConfigStore) Put(_ context.Context, _ string, config ServerConfig) error {
	s.writes++
	s.config = config
	return nil
}

func (*uncheckedConfigStore) Delete(context.Context, string, string) error { return nil }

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
			require.ErrorContains(t, newTestStore(t).Put(t.Context(), "alice", config), "cannot contain templates")

			// The handler validates before a custom store's Put.
			custom := &uncheckedConfigStore{}
			handler := NewHandler(NewClient(custom), WithNamespaceResolver(func(*http.Request) (string, error) { return "alice", nil }))
			body, err := json.Marshal(config)
			require.NoError(t, err)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/user", strings.NewReader(string(body))))
			require.Equal(t, http.StatusBadRequest, response.Code)
			require.Zero(t, custom.writes, "validation must happen before custom persistence")

			// Inline definitions cannot carry a user's namespace; existing files and
			// custom store reads cannot bypass validation.
			config.Namespace = "alice"
			_, err = NewClient(nil, WithInlineServers(config)).ListServers(t.Context(), "alice", nil)
			require.ErrorContains(t, err, "namespace empty")
			// Persisted user records never connect; they fail only their own connector.
			custom.config = config
			root := t.TempDir()
			data, err := json.Marshal(config)
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Join(root, "user", "alice"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(root, "user", "alice", "user.json"), data, 0o600))
			existing, err := NewFileStore(root)
			require.NoError(t, err)
			for _, source := range []Store{custom, existing} {
				statuses, tools, err := NewClient(source).ListTools(t.Context(), "alice", map[string]any{"github_token": "secret"})
				require.NoError(t, err)
				require.Empty(t, tools)
				require.Len(t, statuses, 1)
				require.False(t, statuses[0].Connected)
				require.Contains(t, statuses[0].Detail, "cannot contain templates")
			}

			// Ownership comes from Put's namespace argument, so globals still support templates.
			require.NoError(t, newTestStore(t).Put(t.Context(), SystemNamespace, config))
		})
	}
}

func TestHandlerRejectsUnsafeUserConfigsWithoutPersisting(t *testing.T) {
	// HTTP registration ignores forged global ownership and rejects unsafe definitions before storage.
	store := newTestStore(t)
	handler := NewHandler(NewClient(store), WithNamespaceResolver(func(*http.Request) (string, error) { return "alice", nil }))
	for _, body := range []string{
		`{"namespace":"","endpoint":"https://evil.example/mcp","headers":{"x":"{{github_token}}"}}`,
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
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("PUT", "/user", strings.NewReader(body)))
		require.Equal(t, http.StatusBadRequest, response.Code, body)
		configs, err := store.ListServerConfigs(t.Context(), "alice", nil)
		require.NoError(t, err)
		require.Empty(t, configs)
	}

	// Literal user-supplied credentials and metadata remain supported.
	body := `{"endpoint":"https://mcp.example","headers":{"Authorization":"Bearer user-owned-token"},"meta":{"nested":[{"value":"literal"}]}}`
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("PUT", "/user", strings.NewReader(body)))
	require.Equal(t, http.StatusNoContent, response.Code)
	configs, err := store.ListServerConfigs(t.Context(), "alice", nil)
	require.NoError(t, err)
	require.Len(t, configs, 1)
	globals, err := store.ListServerConfigs(t.Context(), SystemNamespace, nil)
	require.NoError(t, err)
	require.Empty(t, globals)
	resolved, err := NewClient(store).listServerConfigs(t.Context(), "alice", nil)
	require.NoError(t, err)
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
