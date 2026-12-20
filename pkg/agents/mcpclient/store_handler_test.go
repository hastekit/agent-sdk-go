package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/stretchr/testify/require"
)

func TestInlineServersAreCopiedAndValidated(t *testing.T) {
	// Definitions are copied in and out, so no caller mutation reaches the client.
	configs := []ServerConfig{{Name: "docs", Endpoint: "https://inline.example/mcp", Headers: map[string]string{"key": "original"}}}
	client := NewClient(NewInlineStore(configs...))
	configs[0].Headers["key"] = "mutated"
	resolved, err := client.listServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Equal(t, "original", resolved.configs["docs"].Headers["key"])
	resolved.configs["docs"].Headers["key"] = "changed again"
	resolved, err = client.listServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: ""}})
	require.NoError(t, err)
	require.Equal(t, "original", resolved.configs["docs"].Headers["key"])

	// An inline definition is the developer's; one that names a namespace, or
	// an invalid value, fails the listing.
	for _, bad := range []ServerConfig{
		{Name: "docs", Namespace: "alice", Endpoint: "https://inline.example/mcp"},
		{Name: "docs", Transport: "carrier-pigeon"},
	} {
		_, err = NewClient(NewInlineStore(bad)).ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
		require.Error(t, err)
	}

	// A host's store decides which of two same-named servers to list; this
	// one lists the developer's, marked always on.
	persisted := newTestStore(t)
	require.NoError(t, persisted.Put(t.Context(), "alice", ServerConfig{Name: "docs", Endpoint: "https://user.example/mcp"}))
	pinned := configs[0]
	pinned.AlwaysOn = true
	client = NewClient(persisted.withGlobals(pinned))
	resolved, err = client.listServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Equal(t, "https://inline.example/mcp", resolved.configs["docs"].Endpoint)
	require.Equal(t, "", resolved.configs["docs"].Namespace)
	require.Empty(t, resolved.invalid)
	servers, err := client.ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Equal(t, []ListedServer{{Name: "docs", AlwaysOn: true}}, servers)
}

// scopeConfigStore records the scopes it is read for.
type scopeConfigStore struct{ scopes []agents.Scope }

func (s *scopeConfigStore) ListServerConfigs(_ context.Context, scope agents.Scope) ([]ServerConfig, error) {
	s.scopes = append(s.scopes, scope)
	return nil, nil
}

func TestClientReadsItsStoreForTheRunsScope(t *testing.T) {
	// One read per listing, for the whole scope.
	store := &scopeConfigStore{}
	client := NewClient(store)
	scope := agents.Scope{Principal: agents.Principal{ID: "alice", Attributes: map[string]string{"tenant": "acme"}, Namespace: "alice"}, ThreadID: "thread"}
	_, _, err := client.ListTools(t.Context(), scope)
	require.NoError(t, err)
	require.Equal(t, []agents.Scope{scope}, store.scopes)

	// A developer's server defined twice fails clearly instead of choosing one
	// by accident.
	configs := []ServerConfig{{Name: "duplicate", Endpoint: "https://example.com/mcp"}}
	client = NewClient(NewInlineStore(append(configs, configs...)...))
	_, _, err = client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.ErrorContains(t, err, "duplicate")
}

func TestHandlerListsTheCatalogAndNeverWrites(t *testing.T) {
	store := newTestStore(t)
	store.withGlobals(ServerConfig{Name: "global", Endpoint: "https://global.example/mcp", Headers: map[string]string{"Authorization": "secret-header"}})
	require.NoError(t, store.Put(t.Context(), "alice", ServerConfig{Name: "mine", Endpoint: "https://mine.example/mcp", Headers: map[string]string{"key": "secret-user"}}))
	require.NoError(t, store.Put(t.Context(), "bob", ServerConfig{Name: "private", Endpoint: "https://bob.example/mcp"}))
	handler := NewHandler(NewClient(store), WithPrincipalResolver(func(r *http.Request) (agents.Principal, error) {
		return agents.Principal{Namespace: r.Header.Get("Subject")}, nil
	}))
	request := func(method, path, subject, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Subject", subject)
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		return result
	}

	// No namespace, no catalog.
	require.Equal(t, http.StatusForbidden, request("GET", "/", "", "").Code)

	// The listing shows the developer's servers read-only and the namespace's
	// own as its to change, without secrets or other namespaces' servers.
	response := request("GET", "/", "alice", "")
	require.Equal(t, http.StatusOK, response.Code)
	require.NotContains(t, response.Body.String(), "secret")
	var summaries []ConnectorInfo
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &summaries))
	require.Equal(t, []ConnectorInfo{
		{Name: "global", ReadOnly: true},
		{Name: "mine", Namespace: "alice"},
	}, summaries)

	// Writes are the host's routes, not the SDK's.
	for _, method := range []string{"PUT", "DELETE"} {
		require.NotEqual(t, http.StatusNoContent, request(method, "/mine", "alice", `{"endpoint":"https://evil.example/mcp"}`).Code)
	}
	records, err := store.ListServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Len(t, records, 2)
}

func TestOAuthHandlerReadsStoreBeforeDiscovery(t *testing.T) {
	// No MCP client or tool listing is needed to start authorization.
	provider := authorizationProvider(t)
	store := newTestStore(t)
	config := ServerConfig{Name: "mail", Endpoint: "https://mail.example/mcp", Authorization: oauthTestConfig("https://accounts.example/token")}
	config.Authorization.RedirectURL = "https://app.example/mail/callback"
	require.NoError(t, store.Put(t.Context(), "alice", config))
	handler := NewHandler(NewClient(store), WithOAuth(provider), WithPrincipalResolver(func(*http.Request) (agents.Principal, error) { return agents.Principal{Namespace: "alice"}, nil }))
	connect := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("GET", "/mail/connect", nil))
		return response
	}
	response := connect()
	require.Equal(t, http.StatusFound, response.Code)
	require.Contains(t, response.Header().Get("Location"), "client_id=client")

	// Future flows immediately use edited settings, with no provider registration or restart.
	config.Authorization.ClientID = "replacement"
	require.NoError(t, store.Put(t.Context(), "alice", config))
	response = connect()
	require.Equal(t, http.StatusFound, response.Code)
	require.Contains(t, response.Header().Get("Location"), "client_id=replacement")
	require.NoError(t, store.Delete(t.Context(), "alice", "mail"))
	require.Equal(t, http.StatusNotFound, connect().Code)
}

// The connector routes read the store for the same scope a run would: the
// requester's principal and namespace. A principal that cannot be resolved
// refuses the request.
func TestHandlerReadsItsStoreForTheRequestersScope(t *testing.T) {
	provider := authorizationProvider(t)
	store := &scopeConfigStore{}
	who := agents.Principal{ID: "alice", Namespace: "alice", Attributes: map[string]string{"tenant": "acme"}}
	handler := NewHandler(NewClient(store), WithOAuth(provider),
		WithPrincipalResolver(func(r *http.Request) (agents.Principal, error) {
			if r.Header.Get("X-User") == "" {
				return agents.Principal{}, errors.New("no session")
			}
			return who, nil
		}))
	serve := func(path, user string) int {
		req := httptest.NewRequest("GET", path, nil)
		if user != "" {
			req.Header.Set("X-User", user)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response.Code
	}

	require.Equal(t, http.StatusOK, serve("/", "alice"))
	require.Equal(t, http.StatusNotFound, serve("/mail/connect", "alice"), "the store lists no mail server")
	want := agents.Scope{Principal: who}
	require.Equal(t, []agents.Scope{want, want}, store.scopes)

	store.scopes = nil
	require.Equal(t, http.StatusForbidden, serve("/", ""))
	require.Equal(t, http.StatusForbidden, serve("/mail/connect", ""))
	require.Empty(t, store.scopes, "a refused request reads nothing")
}
