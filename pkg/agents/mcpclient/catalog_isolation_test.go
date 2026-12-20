package mcpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// recordStore returns persisted records verbatim, like a database adapter
// that skips validation: records with no namespace, the developer's, for
// every namespace, then the namespace's own.
type recordStore struct {
	mu      sync.Mutex
	records []ServerConfig
}

func (s *recordStore) ListServerConfigs(_ context.Context, scope agents.Scope) ([]ServerConfig, error) {
	namespace := scope.Principal.Namespace
	s.mu.Lock()
	defer s.mu.Unlock()
	result := []ServerConfig{}
	for _, record := range s.records {
		if record.Namespace == "" || record.Namespace == namespace {
			result = append(result, record)
		}
	}
	return result, nil
}

func (s *recordStore) Put(_ context.Context, namespace string, config ServerConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	config.Namespace = namespace
	s.records = append(s.records, config)
	return nil
}

func (s *recordStore) Delete(_ context.Context, namespace, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.records[:0]
	for _, record := range s.records {
		if record.Namespace != namespace || record.Name != name {
			kept = append(kept, record)
		}
	}
	s.records = kept
	return nil
}

func statusNames(statuses []agents.ConnectorStatus) []string {
	names := make([]string, 0, len(statuses))
	for _, status := range statuses {
		names = append(names, status.Name)
	}
	return names
}

func TestUserConfigsCannotUseSharedCredentials(t *testing.T) {
	// Registration rejects the flag for users while developer-owned globals keep it.
	config := catalogConfig("vault", "https://vault.example/mcp")
	config.UseCredentials = true
	require.ErrorContains(t, newTestStore(t).Put(t.Context(), "alice", config), "shared credential provider")
	require.NoError(t, newTestStore(t).Put(t.Context(), "", config))

	// A host checks a user's definition with ValidateServerConfig before keeping it.
	owned := config
	owned.Namespace = "alice"
	require.ErrorContains(t, ValidateServerConfig(owned), "shared credential provider")

	// A record that bypassed registration never reaches the application's provider.
	var calls atomic.Int32
	provider := CredentialProviderFn(func(context.Context, agents.Scope, ServerConfig) (*Credential, error) {
		calls.Add(1)
		return &Credential{TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "application-secret"})}, nil
	})
	config.Namespace = "alice"
	statuses, tools, err := NewClient(&recordStore{records: []ServerConfig{config}}, WithCredentials(provider)).ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Empty(t, tools)
	require.Len(t, statuses, 1)
	require.Contains(t, statuses[0].Detail, "shared credential provider")
	require.Zero(t, calls.Load())
}

func TestInvalidUserRecordsFailOnlyTheirConnector(t *testing.T) {
	// A database may hold records written before a validation rule existed, or duplicates.
	global := catalogConfig("docs", catalogServer(t, "global"))
	good := catalogConfig("good", userCatalogServer(t, "good"))
	good.Namespace = "alice"
	private := catalogConfig("private", "http://10.0.0.5/mcp")
	private.Namespace = "alice"
	duplicate := catalogConfig("dup", "https://dup.example/mcp")
	duplicate.Namespace = "alice"
	source := &recordStore{records: []ServerConfig{global, good, private, duplicate, duplicate}}
	// One store holds both: the global is its record with no namespace.
	client := NewClient(source)

	// Usable connectors keep working; each bad record fails alone.
	statuses, tools, err := client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Len(t, tools, 6)
	// Servers keep the store's order.
	require.Equal(t, []string{"docs", "good", "private", "dup"}, statusNames(statuses))
	require.True(t, statuses[0].Connected)
	require.True(t, statuses[1].Connected)
	require.Contains(t, statuses[2].Detail, "public network addresses")
	require.Contains(t, statuses[3].Detail, "duplicate")

	// Disabling an unusable connector removes its status like any other.
	statuses, _, err = client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}}, agents.MCPSelection{Disable: []string{"dup", "private"}})
	require.NoError(t, err)
	require.Equal(t, []string{"docs", "good"}, statusNames(statuses))

	// Calls report the configuration problem instead of connecting.
	call := &agents.ToolCall{Principal: agents.Principal{Namespace: "alice"}, FunctionCallMessage: &responses.FunctionCallMessage{Name: "private__read", Arguments: "{}"}}
	_, err = client.CallTool(t.Context(), &agents.BaseTool{Name: "read", MCPServerName: "private"}, call)
	require.ErrorContains(t, err, "invalid MCP server configuration")

	// The owner can still see why, and the host's routes can delete the records.
	handler := NewHandler(client, WithPrincipalResolver(func(*http.Request) (agents.Principal, error) { return agents.Principal{Namespace: "alice"}, nil }))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, response.Code)
	var listed []ConnectorInfo
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &listed))
	problems := map[string]string{}
	for _, info := range listed {
		problems[info.Name] = info.Error
		if info.Name == "private" {
			require.False(t, info.ReadOnly)
		}
	}
	require.Empty(t, problems["good"])
	require.Contains(t, problems["private"], "public network addresses")
	for _, name := range []string{"dup", "private"} {
		require.NoError(t, source.Delete(t.Context(), "alice", name))
	}
	statuses, _, err = client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Equal(t, []string{"docs", "good"}, statusNames(statuses))

	// A broken record of the developer's fails alone too.
	source.records = append(source.records, ServerConfig{Name: "broken"})
	statuses, _, err = client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Equal(t, []string{"docs", "good", "broken"}, statusNames(statuses))
	require.Contains(t, statuses[2].Detail, "requires an endpoint")
}

func TestStoreIsolatesBadUserRecords(t *testing.T) {
	// One user's unsafe or unreadable record neither fails loading nor blocks the writes that repair it.
	store := newTestStore(t)
	store.putRaw("", ServerConfig{Name: "docs", Endpoint: "https://docs.example/mcp"})
	store.putRaw("alice", ServerConfig{Name: "bad", Endpoint: "http://127.0.0.1/mcp"})
	// A record the store could not read is listed by name alone.
	store.putRaw("alice", ServerConfig{Name: "corrupt"})
	resolved, err := NewClient(store).listServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "bob"}})
	require.NoError(t, err)
	require.Empty(t, resolved.invalid)
	resolved, err = NewClient(store).listServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Contains(t, resolved.configs, "docs")
	require.Contains(t, resolved.invalid["bad"].Error(), "public network addresses")
	require.ErrorContains(t, resolved.invalid["corrupt"], "endpoint")
	require.NoError(t, store.Put(t.Context(), "alice", catalogConfig("ok", "https://ok.example/mcp")))
	require.NoError(t, store.Delete(t.Context(), "alice", "bad"))
	require.NoError(t, store.Delete(t.Context(), "alice", "corrupt"))
	resolved, err = NewClient(store).listServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Empty(t, resolved.invalid)
	require.Contains(t, resolved.configs, "ok")

	// So does a broken record of the developer's.
	store.putRaw("", ServerConfig{Name: "docs"})
	resolved, err = NewClient(store).listServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.ErrorContains(t, resolved.invalid["docs"], "requires an endpoint")
	require.Contains(t, resolved.configs, "ok")
}

func TestUserToolCollisionsFailOnlyThatConnector(t *testing.T) {
	store := newTestStore(t)
	global := catalogConfig("docs", catalogServer(t, "global"))
	global.ToolPrefix = ""
	require.NoError(t, store.Put(t.Context(), "", global))

	// "a-user" sorts before "docs" but cannot claim a global's tool names.
	first := catalogConfig("a-user", userCatalogServer(t, "first"))
	first.ToolPrefix = ""
	mine := catalogConfig("mine", userCatalogServer(t, "mine"))
	mine.ToolPrefix = "shared__"
	other := catalogConfig("other", userCatalogServer(t, "other"))
	other.ToolPrefix = "shared__"
	for _, config := range []ServerConfig{first, mine, other} {
		require.NoError(t, store.Put(t.Context(), "alice", config))
	}
	client := NewClient(store)
	statuses, tools, err := client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Len(t, tools, 6)
	require.Equal(t, []string{"docs", "a-user", "mine", "other"}, statusNames(statuses))
	require.True(t, statuses[0].Connected)
	require.Contains(t, statuses[1].Detail, "conflicts with another connector")
	require.True(t, statuses[2].Connected)
	require.Contains(t, statuses[3].Detail, "conflicts with another connector")
	var servers []string
	for _, tool := range tools {
		servers = append(servers, tool.GetToolDescriptor().MCPServerName)
	}
	require.ElementsMatch(t, []string{"docs", "docs", "docs", "mine", "mine", "mine"}, servers)

	// A server of the developer's that collides fails alone too: the store
	// lists it after docs, which keeps its tools.
	clash := catalogConfig("zz", catalogServer(t, "zz"))
	clash.ToolPrefix = ""
	require.NoError(t, store.Put(t.Context(), "", clash))
	statuses, _, err = client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Equal(t, []string{"docs", "zz", "a-user", "mine", "other"}, statusNames(statuses))
	require.True(t, statuses[0].Connected)
	require.Contains(t, statuses[1].Detail, "conflicts with another connector")
}

func TestOAuthCredentialKeyBindsOwnerAndClient(t *testing.T) {
	// Owner, OAuth client, and token endpoint select the grant; other settings do not.
	base := ServerConfig{Name: "mail", Endpoint: "https://mail.example/mcp", Authorization: oauthTestConfig("https://accounts.example/token")}
	user := base
	userAuth := *base.Authorization
	userAuth.RedirectURL = "https://app.example/callback"
	user.Namespace, user.Authorization = "alice", &userAuth
	otherClient := base
	otherClient.Authorization = oauthTestConfig("https://accounts.example/token")
	otherClient.Authorization.ClientID = "other"
	otherTokenURL := base
	otherTokenURL.Authorization = oauthTestConfig("https://other.example/token")
	sameGrant := base
	sameGrant.Endpoint = "https://mail2.example/mcp"
	sameGrant.Authorization = oauthTestConfig("https://accounts.example/token")
	sameGrant.Authorization.Scopes = []string{"read", "write"}
	key := OAuthCredentialKey(base)
	require.NotEqual(t, key, OAuthCredentialKey(user))
	require.NotEqual(t, key, OAuthCredentialKey(otherClient))
	require.NotEqual(t, key, OAuthCredentialKey(otherTokenURL))
	require.Equal(t, key, OAuthCredentialKey(sameGrant))

	// A grant for the global definition never serves a same-named user definition or another client.
	provider := authorizationProvider(t)
	require.NoError(t, provider.store.Save(t.Context(), "alice", key, &oauth2.Token{AccessToken: "global-grant"}))
	_, err := provider.Resolve(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}}, base)
	require.NoError(t, err)
	_, err = provider.Resolve(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}}, user)
	require.ErrorIs(t, err, ErrCredentialNotFound)
	_, err = provider.Resolve(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}}, otherClient)
	require.ErrorIs(t, err, ErrCredentialNotFound)

	// A user-owned definition only ever resolves for its owner.
	require.NoError(t, provider.store.Save(t.Context(), "bob", OAuthCredentialKey(user), &oauth2.Token{AccessToken: "bob-grant"}))
	_, err = provider.Resolve(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "bob"}}, user)
	require.ErrorContains(t, err, "another namespace")
}
