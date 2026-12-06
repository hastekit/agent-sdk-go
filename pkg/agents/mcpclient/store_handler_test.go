package mcpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInlineServersAreCopiedAndValidated(t *testing.T) {
	// Definitions are copied in and out, so no caller mutation reaches the client.
	configs := []ServerConfig{{Name: "docs", Endpoint: "https://inline.example/mcp", Headers: map[string]string{"key": "original"}}}
	client := NewClient(nil, WithInlineServers(configs...))
	configs[0].Headers["key"] = "mutated"
	resolved, err := client.listServerConfigs(t.Context(), "alice", nil)
	require.NoError(t, err)
	require.Equal(t, "original", resolved.configs["docs"].Headers["key"])
	resolved.configs["docs"].Headers["key"] = "changed again"
	resolved, err = client.listServerConfigs(t.Context(), "", nil)
	require.NoError(t, err)
	require.Equal(t, "original", resolved.configs["docs"].Headers["key"])

	// The client sets an inline definition's namespace; one that names its own, or
	// an invalid value, fails the listing.
	for _, bad := range []ServerConfig{
		{Name: "docs", Namespace: "alice", Endpoint: "https://inline.example/mcp"},
		{Name: "docs", Transport: "carrier-pigeon"},
	} {
		_, err = NewClient(nil, WithInlineServers(bad)).ListServers(t.Context(), "alice", nil)
		require.Error(t, err)
	}

	// An inline server is global: always on, and it shadows a user's server with the same name.
	persisted := newTestStore(t)
	require.NoError(t, persisted.Put(t.Context(), "alice", ServerConfig{Name: "docs", Endpoint: "https://user.example/mcp"}))
	client = NewClient(persisted, WithInlineServers(configs...))
	resolved, err = client.listServerConfigs(t.Context(), "alice", nil)
	require.NoError(t, err)
	require.Equal(t, "https://inline.example/mcp", resolved.configs["docs"].Endpoint)
	require.Equal(t, "", resolved.configs["docs"].Namespace)
	require.Empty(t, resolved.invalid)
	servers, err := client.ListServers(t.Context(), "alice", nil)
	require.NoError(t, err)
	require.Equal(t, []ListedServer{{Name: "docs", AlwaysOn: true}}, servers)
}

// contextConfigStore records the namespaces it is read under, and the run
// context each read carries.
type contextConfigStore struct {
	namespaces  []string
	runContexts []map[string]any
}

func (s *contextConfigStore) ListServerConfigs(_ context.Context, namespace string, runContext map[string]any) ([]ServerConfig, error) {
	s.namespaces = append(s.namespaces, namespace)
	s.runContexts = append(s.runContexts, runContext)
	return nil, nil
}

func TestClientReadsItsStoreUnderEachNamespace(t *testing.T) {
	// Globals are read under SystemNamespace and the run's own servers under the
	// authoritative namespace; both reads receive the same run context.
	store := &contextConfigStore{}
	client := NewClient(store)
	_, _, err := client.ListTools(t.Context(), "alice", map[string]any{"thread_id": "thread"})
	require.NoError(t, err)
	require.Equal(t, []string{SystemNamespace, "alice"}, store.namespaces)
	for _, runContext := range store.runContexts {
		require.Equal(t, "thread", runContext["thread_id"])
	}

	// No run lists as SystemNamespace, which would show globals as a user's own.
	_, _, err = client.ListTools(t.Context(), SystemNamespace, nil)
	require.ErrorContains(t, err, "reserved")

	// A global defined twice fails clearly instead of choosing one by accident,
	// whether both are inline or one is stored.
	configs := []ServerConfig{{Name: "duplicate", Endpoint: "https://example.com/mcp"}}
	client = NewClient(nil, WithInlineServers(append(configs, configs...)...))
	_, _, err = client.ListTools(t.Context(), "alice", nil)
	require.ErrorContains(t, err, "duplicate")
	stored := newTestStore(t)
	require.NoError(t, stored.Put(t.Context(), SystemNamespace, configs[0]))
	_, _, err = NewClient(stored, WithInlineServers(configs...)).ListTools(t.Context(), "alice", nil)
	require.ErrorContains(t, err, "duplicate")
}

func TestHandlerOwnsNamespaceAndProtectsDeveloperConfigs(t *testing.T) {
	// Use real file persistence so HTTP updates can be verified across store instances.
	root := t.TempDir()
	store, err := NewFileStore(root)
	require.NoError(t, err)
	global := ServerConfig{Name: "global", Endpoint: "https://global.example/mcp", Headers: map[string]string{"Authorization": "secret-header"}}
	require.NoError(t, store.Put(t.Context(), "bob", ServerConfig{Name: "private", Endpoint: "https://bob.example/mcp"}))
	handler := NewHandler(NewClient(store, WithInlineServers(global)), WithNamespaceResolver(func(r *http.Request) (string, error) { return r.Header.Get("Subject"), nil }))
	request := func(method, path, subject, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Subject", subject)
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		return result
	}

	// Request bodies cannot choose another subject or replace a developer-owned connector.
	require.Equal(t, http.StatusForbidden, request("GET", "/", "", "").Code)
	require.Equal(t, http.StatusForbidden, request("GET", "/", SystemNamespace, "").Code)
	require.Equal(t, http.StatusForbidden, request("PUT", "/sneaky", SystemNamespace, `{"endpoint":"https://evil.example/mcp"}`).Code)
	require.Equal(t, http.StatusForbidden, request("PUT", "/global", "alice", `{"endpoint":"https://evil.example/mcp"}`).Code)
	require.Equal(t, http.StatusForbidden, request("DELETE", "/global", "alice", "").Code)
	require.Equal(t, http.StatusNoContent, request("PUT", "/mine", "alice", `{"name":"ignored","namespace":"bob","endpoint":"https://mine.example/mcp","headers":{"key":"secret-user"}}`).Code)
	require.Equal(t, http.StatusBadRequest, request("PUT", "/shell", "alice", `{"transport":"stdio","command":["sh"]}`).Code)

	// Listing includes visible summaries without configuration secrets or other users' connectors.
	response := request("GET", "/", "alice", "")
	require.Equal(t, http.StatusOK, response.Code)
	require.NotContains(t, response.Body.String(), "secret")
	var summaries []ConnectorInfo
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &summaries))
	require.Len(t, summaries, 2)
	require.True(t, summaries[0].ReadOnly)
	require.False(t, summaries[1].ReadOnly)
	reopened, err := NewFileStore(root)
	require.NoError(t, err)
	records, err := reopened.ListServerConfigs(t.Context(), "alice", nil)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, "mine", records[0].Name)
	require.Equal(t, "https://mine.example/mcp", records[0].Endpoint)
	require.FileExists(t, filepath.Join(root, "user", "alice", "mine.json"))
	globals, err := reopened.ListServerConfigs(t.Context(), SystemNamespace, nil)
	require.NoError(t, err)
	require.Empty(t, globals)

	// Deleting a same-named entry in another namespace never removes that user's record.
	require.Equal(t, http.StatusNoContent, request("DELETE", "/private", "alice", "").Code)
	records, err = reopened.ListServerConfigs(t.Context(), "bob", nil)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, "private", records[0].Name)
	require.Equal(t, http.StatusNoContent, request("DELETE", "/mine", "alice", "").Code)
}

func TestOAuthHandlerReadsStoreBeforeDiscovery(t *testing.T) {
	// No MCP client or tool listing is needed to start authorization.
	provider := authorizationProvider(t)
	store := newTestStore(t)
	config := ServerConfig{Name: "mail", Endpoint: "https://mail.example/mcp", Authorization: oauthTestConfig("https://accounts.example/token")}
	config.Authorization.RedirectURL = "https://app.example/mail/callback"
	require.NoError(t, store.Put(t.Context(), "alice", config))
	handler := NewHandler(NewClient(store), WithOAuth(provider), WithNamespaceResolver(func(*http.Request) (string, error) { return "alice", nil }))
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

// provisionedStore stands in for application-managed records, such as a
// per-user server the application provisions: the user's own, but read-only.
// It has no globals.
type provisionedStore struct{}

func (provisionedStore) ListServerConfigs(_ context.Context, namespace string, _ map[string]any) ([]ServerConfig, error) {
	if namespace == SystemNamespace {
		return nil, nil
	}
	return []ServerConfig{{Name: "provisioned", Namespace: namespace, Endpoint: "https://provisioned.example/mcp"}}, nil
}

func TestHandlerNeverWritesReadOnlyStores(t *testing.T) {
	docs := ServerConfig{Name: "docs", Endpoint: "https://docs.example/mcp"}
	serve := func(user Store) func(method, path, body string) *httptest.ResponseRecorder {
		handler := NewHandler(NewClient(user, WithInlineServers(docs)), WithNamespaceResolver(func(*http.Request) (string, error) { return "alice", nil }))
		return func(method, path, body string) *httptest.ResponseRecorder {
			result := httptest.NewRecorder()
			handler.ServeHTTP(result, httptest.NewRequest(method, path, strings.NewReader(body)))
			return result
		}
	}
	listed := func(request func(method, path, body string) *httptest.ResponseRecorder) map[string]bool {
		response := request("GET", "/", "")
		require.Equal(t, http.StatusOK, response.Code)
		var summaries []ConnectorInfo
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &summaries))
		readOnly := map[string]bool{}
		for _, summary := range summaries {
			readOnly[summary.Name] = summary.ReadOnly
		}
		return readOnly
	}

	// Globals are listed read-only; the store's records are editable.
	store := newTestStore(t)
	require.NoError(t, store.Put(t.Context(), "alice", ServerConfig{Name: "mine", Endpoint: "https://mine.example/mcp"}))
	request := serve(store)
	require.Equal(t, map[string]bool{"docs": true, "mine": false}, listed(request))
	require.Equal(t, http.StatusForbidden, request("PUT", "/docs", `{"endpoint":"https://evil.example/mcp"}`).Code)
	require.Equal(t, http.StatusForbidden, request("DELETE", "/docs", "").Code)
	records, err := store.ListServerConfigs(t.Context(), "alice", nil)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, http.StatusNoContent, request("PUT", "/mine", `{"endpoint":"https://mine.example/v2"}`).Code)
	require.Equal(t, http.StatusNoContent, request("DELETE", "/mine", "").Code)

	// A store that cannot persist lists the user's servers read-only and refuses writes.
	request = serve(provisionedStore{})
	require.Equal(t, map[string]bool{"docs": true, "provisioned": true}, listed(request))
	for _, name := range []string{"provisioned", "new"} {
		require.Equal(t, http.StatusForbidden, request("PUT", "/"+name, `{"endpoint":"https://evil.example/mcp"}`).Code, name)
		require.Equal(t, http.StatusForbidden, request("DELETE", "/"+name, "").Code, name)
	}
}
