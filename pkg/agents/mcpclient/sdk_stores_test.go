package mcpclient

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/stretchr/testify/require"
)

func writeConfigFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp.json")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

// A FileStore serves its file's servers to every namespace, always on where
// the file says so, and reads the file again on every listing.
func TestFileStoreReadsOneFileForEveryNamespace(t *testing.T) {
	path := writeConfigFile(t, `{"servers": [{"name": "docs", "endpoint": "https://docs.example/mcp", "alwaysOn": true}]}`)
	store, err := NewFileStore(path)
	require.NoError(t, err)
	for _, namespace := range []string{"", "alice", "bob"} {
		listed, err := NewClient(store).ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: namespace}})
		require.NoError(t, err)
		require.Equal(t, []ListedServer{{Name: "docs", AlwaysOn: true}}, listed)
	}

	require.NoError(t, os.WriteFile(path, []byte(`{"servers": [{"name": "docs", "endpoint": "https://docs.example/mcp"}, {"name": "wiki", "endpoint": "https://wiki.example/mcp"}]}`), 0o600))
	listed, err := NewClient(store).ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Len(t, listed, 2, "an edit applies on the next listing")

	// The file is the developer's, so a broken one fails the listing.
	for _, bad := range []string{`not json`, `{"servers": [{"name": "x", "endpoint": "https://x.example/mcp", "namespace": "alice"}]}`, `{"server": []}`} {
		require.NoError(t, os.WriteFile(path, []byte(bad), 0o600))
		_, err := NewClient(store).ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
		require.Error(t, err, bad)
	}
	require.NoError(t, os.WriteFile(path, []byte(`{}`), 0o600))
	listed, err = NewClient(store).ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Empty(t, listed)

	_, err = NewFileStore(filepath.Join(t.TempDir(), "missing.json"))
	require.Error(t, err)
	_, err = NewFileStore(t.TempDir())
	require.Error(t, err, "a folder is not a config file")
	_, err = NewFileStore(" ")
	require.Error(t, err)
}

// An InlineStore copies its servers and serves them to every namespace.
func TestInlineStoreCopiesItsServers(t *testing.T) {
	headers := map[string]string{"Authorization": "Bearer one"}
	store := NewInlineStore(ServerConfig{Name: "docs", Endpoint: "https://docs.example/mcp", Headers: headers})
	headers["Authorization"] = "Bearer two"
	listed, err := store.ListServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Equal(t, "Bearer one", listed[0].Headers["Authorization"])

	_, err = NewInlineStore(ServerConfig{Name: "docs", Endpoint: "https://docs.example/mcp", Namespace: "alice"}).ListServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.Error(t, err, "an inline server is the developer's")
	_, err = NewClient(NewInlineStore(ServerConfig{Name: "docs"})).ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.Error(t, err, "an invalid server fails the listing")
}

// A store may hand a namespace only its own servers and the developer's.
func TestStoreCannotReturnAnotherNamespacesServer(t *testing.T) {
	store := newTestStore(t)
	store.putRaw("bob", catalogConfig("docs", "https://docs.example/mcp"))
	_, err := NewClient(store).ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "bob"}})
	require.NoError(t, err)
	_, err = NewClient(namespaceStore{store: store, as: "bob"}).ListServers(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.ErrorContains(t, err, "another namespace")
}
