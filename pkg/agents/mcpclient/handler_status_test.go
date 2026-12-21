package mcpclient

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestHandlerReportsOAuthConnectionAndDisconnectForgetsIt(t *testing.T) {
	store := newTestStore(t)
	config := ServerConfig{Name: "mail", Endpoint: "https://mail.example/mcp", Authorization: oauthTestConfig("https://accounts.example/token")}
	config.Authorization.RedirectURL = "https://app.example/mcp/mail/callback"
	require.NoError(t, store.Put(t.Context(), "alice", config))
	require.NoError(t, store.Put(t.Context(), "alice", ServerConfig{Name: "docs", Endpoint: "https://docs.example/mcp"}))
	provider := authorizationProvider(t)
	alice := WithPrincipalResolver(func(*http.Request) (agents.Principal, error) { return agents.Principal{Namespace: "alice"}, nil })
	list := func(handler http.Handler) map[string]ConnectorInfo {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
		require.Equal(t, http.StatusOK, recorder.Code)
		var infos []ConnectorInfo
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &infos))
		result := map[string]ConnectorInfo{}
		for _, info := range infos {
			result[info.Name] = info
		}
		return result
	}

	// Connection status appears only for OAuth servers, and only when OAuth routes exist.
	handler := NewHandler(NewClient(store), alice, WithOAuth(provider))
	infos := list(handler)
	require.NotNil(t, infos["mail"].Connected)
	require.False(t, *infos["mail"].Connected)
	require.Nil(t, infos["docs"].Connected)
	require.Nil(t, list(NewHandler(NewClient(store), alice))["mail"].Connected)

	stored := config
	stored.Namespace = "alice"
	key := OAuthCredentialKey(stored)
	require.NoError(t, provider.store.Save(t.Context(), principal.Principal{Namespace: "alice"}, key, &oauth2.Token{AccessToken: "alice-token"}))
	require.True(t, *list(handler)["mail"].Connected)

	// A host deleting the server disconnects it first, forgetting the user's grant.
	require.NoError(t, provider.Disconnect(t.Context(), principal.Principal{Namespace: "alice"}, stored))
	_, err := provider.store.Load(t.Context(), principal.Principal{Namespace: "alice"}, key)
	require.ErrorIs(t, err, ErrCredentialNotFound)
	require.False(t, *list(handler)["mail"].Connected)
	require.NoError(t, store.Delete(t.Context(), "alice", "mail"))
	require.NotContains(t, list(handler), "mail")
}
