package mcpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cacheableServer answers tools/list with the directives a 2026-07-28 server
// sends (SEP-2549), and counts how often it was actually asked.
func cacheableServer(t *testing.T, ttl time.Duration, scope string, versions ...string) (url string, lists func() int) {
	t.Helper()
	calls := 0

	server := mcp.NewServer(&mcp.Implementation{Name: "cacheable", Version: "0.1.0"}, &mcp.ServerOptions{
		SupportedProtocolVersions: versions,
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = int(ttl / time.Millisecond)
			c.CacheScope = scope
		},
	})
	mcp.AddTool(server, &mcp.Tool{Name: "echo"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			list, ok := res.(*mcp.ListToolsResult)
			if !ok {
				return res, err
			}
			if len(versions) > 0 {
				// Simulate a legacy server that does not emit cache directives.
				list.CacheScope = ""
				list.TTLMs = 0
			}
			calls++
			return res, err
		}
	})

	hs := httptest.NewServer(mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: len(versions) == 0}))
	t.Cleanup(func() { hs.CloseClientConnections(); hs.Close() })

	return hs.URL, func() int { return calls }
}

func cachingClient(t *testing.T, url string, cache SchemaCache, opts ...serverOption) *server {
	t.Helper()
	base := []serverOption{withTransport(TransportStreamableHTTP), withSchemaCache(cache)}
	client, err := newServer(context.Background(), "cached", url, append(base, opts...)...)
	require.NoError(t, err)
	return client
}

// A listing the server calls public is the same for everyone, so it is stored
// where every run finds it — one fetch serves the second user.
func TestPublicListingIsSharedAcrossPrincipals(t *testing.T) {
	url, lists := cacheableServer(t, time.Minute, cacheScopePublic)
	cache := newMemCache()

	client := cachingClient(t, url, cache, withCredentials(keyed(&stubProvider{tokens: map[string]string{"cached/ada": "a", "cached/grace": "g"}})))

	ctx := context.Background()
	_, err := client.ListTools(ctx, agents.Scope{Principal: agents.Principal{ID: "ada", Namespace: "default"}})
	require.NoError(t, err)
	_, err = client.ListTools(ctx, agents.Scope{Principal: agents.Principal{ID: "grace", Namespace: "default"}})
	require.NoError(t, err)

	assert.Equal(t, 1, lists(), "the second user reads the first user's entry")
	require.Len(t, cache.keys(), 1)
	assert.NotContains(t, cache.keys()[0], "ada", "a shared entry names no requester")
	assert.NotContains(t, cache.keys()[0], "grace")
}

// A listing the server calls private varies by who asked, so each principal
// gets an entry of its own and neither can read the other's.
func TestPrivateListingIsKeyedPerPrincipal(t *testing.T) {
	url, lists := cacheableServer(t, time.Minute, cacheScopePrivate)
	cache := newMemCache()

	client := cachingClient(t, url, cache, withCredentials(keyed(&stubProvider{tokens: map[string]string{"cached/ada": "a", "cached/grace": "g"}})))

	ctx := context.Background()
	for _, user := range []string{"ada", "grace", "ada"} {
		_, err := client.ListTools(ctx, agents.Scope{Principal: agents.Principal{ID: user, Namespace: "default"}})
		require.NoError(t, err)
	}

	assert.Equal(t, 2, lists(), "two principals, two fetches — the third call is a hit")
	keys := cache.keys()
	require.Len(t, keys, 2)
	assert.True(t, strings.HasSuffix(keys[0], "|ada") || strings.HasSuffix(keys[0], "|grace"))
}

// A server too old to have been asked said nothing, and silence is not the
// promise that an explicit "public" is.
func TestAServerThatSaysNothingIsTreatedAsPrivate(t *testing.T) {
	url, lists := cacheableServer(t, 0, "", "2025-11-25") // legacy: no cache directives
	cache := newMemCache()

	client := cachingClient(t, url, cache,
		withCacheTTL(time.Minute),
		withCredentials(keyed(&stubProvider{
			tokens: map[string]string{"cached/ada": "a", "cached/grace": "g"}})))

	ctx := context.Background()
	_, err := client.ListTools(ctx, agents.Scope{Principal: agents.Principal{ID: "ada", Namespace: "default"}})
	require.NoError(t, err)
	_, err = client.ListTools(ctx, agents.Scope{Principal: agents.Principal{ID: "grace", Namespace: "default"}})
	require.NoError(t, err)

	assert.Equal(t, 2, lists(), "one user's listing is not served to another")
	assert.Len(t, cache.keys(), 2)
}

func TestServerTTLIsStoredAndHonoured(t *testing.T) {
	url, lists := cacheableServer(t, 40*time.Millisecond, cacheScopePublic)
	cache := newMemCache()
	client := cachingClient(t, url, cache)

	ctx := context.Background()
	_, err := client.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)

	key := cache.keys()[0]
	assert.Equal(t, 40*time.Millisecond, cache.ttl(key), "the server's ttlMs reaches the store")

	_, err = client.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)
	assert.Equal(t, 1, lists(), "still fresh")

	// Expire it on the entry rather than by sleeping.
	data, ok, err := cache.Get(ctx, key)
	require.NoError(t, err)
	var entry CachedToolEntry
	require.NoError(t, json.Unmarshal(data, &entry))
	require.True(t, ok)
	entry.ExpiresAt = time.Now().Add(-time.Second)
	data, err = json.Marshal(entry)
	require.NoError(t, err)
	require.NoError(t, cache.Set(context.Background(), cache.keys()[0], data, time.Minute))

	_, err = client.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)
	assert.Equal(t, 2, lists(), "a stale entry is refetched, not served")
}

// withCacheTTL bounds what the server asked for, the way a proxy's own max-age
// bounds an upstream's.
func TestConfiguredTTLCapsTheServers(t *testing.T) {
	url, _ := cacheableServer(t, time.Hour, cacheScopePublic)
	cache := newMemCache()
	client := cachingClient(t, url, cache, withCacheTTL(time.Minute))

	_, err := client.ListTools(context.Background(), agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)

	assert.Equal(t, time.Minute, cache.ttl(cache.keys()[0]))
}

// Invalidation cannot know which key the server's answer landed under.
func TestInvalidateDropsBothKeys(t *testing.T) {
	url, lists := cacheableServer(t, time.Minute, cacheScopePublic)
	cache := newMemCache()
	client := cachingClient(t, url, cache, withCredentials(keyed(&stubProvider{tokens: map[string]string{"cached/ada": "a"}})))

	ctx := context.Background()
	run := agents.Scope{Principal: agents.Principal{ID: "ada", Namespace: "default"}}
	_, err := client.ListTools(ctx, run)
	require.NoError(t, err)
	require.Equal(t, 1, lists())

	client.InvalidateToolCache(ctx, run)
	assert.Empty(t, cache.keys())

	_, err = client.ListTools(ctx, run)
	require.NoError(t, err)
	assert.Equal(t, 2, lists())
}

// Without a credential provider the requester is still told apart by the
// credentials it presents, which is how it worked before principals existed.
func TestPrivateListingFallsBackToHeadersWithoutAPrincipal(t *testing.T) {
	url, _ := cacheableServer(t, time.Minute, cacheScopePrivate)
	cache := newMemCache()

	ada := cachingClient(t, url, cache, withHeaders(map[string]string{"X-User": "ada"}))
	grace := cachingClient(t, url, cache, withHeaders(map[string]string{"X-User": "grace"}))

	ctx := context.Background()
	_, err := ada.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)
	_, err = grace.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)

	assert.Len(t, cache.keys(), 2)
}

// What is cached is the server's listing, not any client's view of it. Two
// clients that admit different tools — or expose them under different names —
// read the same entry and narrow it themselves on the way out.
func TestFilterAndPrefixShareOneCacheEntry(t *testing.T) {
	url, lists := cacheableServer(t, time.Minute, cacheScopePublic)
	cache := newMemCache()

	ctx := context.Background()
	unfiltered := cachingClient(t, url, cache)
	filtered := cachingClient(t, url, cache, withToolFilter(ToolFilter{Include: []string{"nothing-matches"}}))
	prefixed := cachingClient(t, url, cache, withToolPrefix("xyz__"))

	all, err := unfiltered.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "echo", all[0].GetToolDescriptor().ToolUnion.OfFunction.Name)

	none, err := filtered.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)
	assert.Empty(t, none, "the filter still applies — it just applies after the cache")

	renamed, err := prefixed.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)
	require.Len(t, renamed, 1)
	assert.Equal(t, "xyz__echo", renamed[0].GetToolDescriptor().ToolUnion.OfFunction.Name)

	assert.Equal(t, 1, lists(), "one listing served all three")
	assert.Equal(t, []string{`mcp:schema:"":"cached"`}, cache.keys())
}

// The key is the connector's name, so a server that moves keeps its entry
// rather than silently starting cold.
func TestCacheKeyFollowsTheConnectorName(t *testing.T) {
	url, _ := cacheableServer(t, time.Minute, cacheScopePublic)
	cache := newMemCache()

	client := cachingClient(t, url, cache)
	_, err := client.ListTools(context.Background(), agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)

	assert.Equal(t, []string{`mcp:schema:"":"cached"`}, cache.keys())
}

func TestZeroServerTTLUsesLocalOverrideOrBypassesCache(t *testing.T) {
	for _, scope := range []string{cacheScopePublic, cacheScopePrivate} {
		for _, ttl := range []time.Duration{0, time.Minute} {
			t.Run(scope+"/"+ttl.String(), func(t *testing.T) {
				url, lists := cacheableServer(t, 0, scope)
				cache := newMemCache()
				client := cachingClient(t, url, cache, withCacheTTL(ttl))
				for range 2 {
					tools, err := client.ListTools(context.Background(), agents.Scope{Principal: agents.Principal{Namespace: "default"}})
					require.NoError(t, err)
					require.Len(t, tools, 1)
				}
				if ttl > 0 {
					assert.Equal(t, 1, lists(), "configured local TTL overrides zero server TTL")
					require.Len(t, cache.keys(), 1)
					assert.Equal(t, ttl, cache.ttl(cache.keys()[0]))
					data, ok, err := cache.Get(context.Background(), cache.keys()[0])
					require.NoError(t, err)
					var entry CachedToolEntry
					require.NoError(t, json.Unmarshal(data, &entry))
					require.True(t, ok)
					require.False(t, entry.ExpiresAt.IsZero())
					entry.ExpiresAt = time.Now().Add(-time.Second)
					data, err = json.Marshal(entry)
					require.NoError(t, err)
					require.NoError(t, cache.Set(context.Background(), cache.keys()[0], data, time.Minute))
					_, err = client.ListTools(context.Background(), agents.Scope{Principal: agents.Principal{Namespace: "default"}})
					require.NoError(t, err)
					assert.Equal(t, 2, lists(), "local TTL override must still expire")
				} else {
					assert.Equal(t, 2, lists(), "zero server TTL without an override must refetch")
					assert.Empty(t, cache.keys(), "zero server TTL must never become an unbounded entry")
				}
			})
		}
	}
}

func TestLegacyServerRetainsCacheTTLFallback(t *testing.T) {
	for _, ttl := range []time.Duration{0, time.Minute} {
		t.Run(ttl.String(), func(t *testing.T) {
			url, lists := cacheableServer(t, 0, "", "2025-11-25")
			cache := newMemCache()
			client := cachingClient(t, url, cache, withCacheTTL(ttl))
			for range 2 {
				_, err := client.ListTools(context.Background(), agents.Scope{Principal: agents.Principal{Namespace: "default"}})
				require.NoError(t, err)
			}
			if ttl > 0 {
				assert.Equal(t, 1, lists())
				require.Len(t, cache.keys(), 1)
				assert.Equal(t, ttl, cache.ttl(cache.keys()[0]))
			} else {
				assert.Equal(t, 2, lists())
				assert.Empty(t, cache.keys())
			}
		})
	}
}

func TestSchemaCacheSharesKVWithOtherUsers(t *testing.T) {
	ctx := context.Background()
	shared := newMemCache()
	// Another user of the same KV, such as an application's own cache, keeps its entries.
	require.NoError(t, shared.Set(ctx, "app:catalog:tenant", []byte(`["entry"]`), time.Minute))
	otherKeys := shared.keys()
	require.NotEmpty(t, otherKeys)
	url, lists := cacheableServer(t, time.Minute, cacheScopePublic)
	client := cachingClient(t, url, shared)
	var err error
	for range 2 {
		_, err = client.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
		require.NoError(t, err)
	}
	require.Equal(t, 1, lists())
	require.NoError(t, client.InvalidateToolCache(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}}))
	require.Equal(t, otherKeys, shared.keys())
	// Malformed data is treated as a miss and replaced with a serialized entry.
	require.NoError(t, shared.Set(ctx, `mcp:schema:"":"cached"`, []byte("broken JSON"), time.Minute))
	_, err = client.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "default"}})
	require.NoError(t, err)
	require.Equal(t, 2, lists())
	data, found, err := shared.Get(ctx, `mcp:schema:"":"cached"`)
	require.NoError(t, err)
	require.True(t, found)
	var entry CachedToolEntry
	require.NoError(t, json.Unmarshal(data, &entry))
	require.Len(t, entry.Tools, 1)
}

func TestDefaultCacheScope(t *testing.T) {
	for _, tc := range []struct {
		name, serverScope, fallback string
		legacy                      bool
		wantFetches                 int
	}{
		{"legacy public", "", CacheScopePublic, true, 1},
		{"legacy private", "", CacheScopePrivate, true, 2},
		{"legacy unset", "", "", true, 2},
		{"explicit private wins", CacheScopePrivate, CacheScopePublic, false, 2},
		{"explicit public wins", CacheScopePublic, CacheScopePrivate, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var versions []string
			if tc.legacy {
				versions = []string{"2025-11-25"}
			}
			url, lists := cacheableServer(t, time.Minute, tc.serverScope, versions...)
			cache := newMemCache()
			client := cachingClient(t, url, cache,
				withDefaultCacheScope(tc.fallback), withCacheTTL(time.Minute),
				withCredentials(keyed(&stubProvider{tokens: map[string]string{"cached/ada": "a", "cached/grace": "g"}})))
			for _, user := range []string{"ada", "grace", "ada"} {
				_, err := client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{ID: user, Namespace: "default"}})
				require.NoError(t, err)
			}
			require.Equal(t, tc.wantFetches, lists())
			require.Len(t, cache.keys(), tc.wantFetches)
		})
	}
}

func TestDefaultCacheScopeDoesNotTrustAnotherClientsFallback(t *testing.T) {
	url, lists := cacheableServer(t, 0, "", "2025-11-25")
	cache := newMemCache()
	makeClient := func(scope string) *server {
		return cachingClient(t, url, cache, withDefaultCacheScope(scope), withCacheTTL(time.Minute),
			withCredentials(keyed(&stubProvider{tokens: map[string]string{"cached/ada": "a", "cached/grace": "g"}})))
	}
	public := makeClient(CacheScopePublic)
	_, err := public.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{ID: "ada", Namespace: "default"}})
	require.NoError(t, err)
	private := makeClient(CacheScopePrivate)
	for range 2 {
		_, err = private.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{ID: "grace", Namespace: "default"}})
		require.NoError(t, err)
	}
	require.Equal(t, 2, lists(), "private client must fetch its own list, then reuse its private entry")
	require.Len(t, cache.keys(), 2)
}

func TestDefaultCacheScopeValidation(t *testing.T) {
	_, err := newServer(t.Context(), "test", "http://localhost", withDefaultCacheScope("publci"))
	require.ErrorContains(t, err, "invalid default MCP cache scope")
	client, err := newServer(t.Context(), "test", "http://localhost", withDefaultCacheScope(CacheScopePublic))
	require.NoError(t, err)
	require.False(t, client.shareable("unknown"), "an unknown explicit scope must not use the fallback")
}

func TestPublicDefaultCacheScopeStillNeedsTTL(t *testing.T) {
	url, lists := cacheableServer(t, 0, "", "2025-11-25")
	cache := newMemCache()
	client := cachingClient(t, url, cache, withDefaultCacheScope(CacheScopePublic))
	for range 2 {
		_, err := client.ListTools(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: "default"}})
		require.NoError(t, err)
	}
	require.Equal(t, 2, lists())
	require.Empty(t, cache.keys())
}
