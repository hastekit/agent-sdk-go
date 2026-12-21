package mcpclient

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
	"github.com/stretchr/testify/require"
)

// stateTokenServer is a token endpoint that counts the codes it exchanges.
func stateTokenServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var exchanges atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		exchanges.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access","refresh_token":"refresh","token_type":"Bearer","expires_in":3600}`))
	}))
	t.Cleanup(server.Close)
	return server, &exchanges
}

// process is one process's handler for ada, its provider sealing with key
// (its own when nil) and keeping grants in store.
func process(t *testing.T, store CredentialStore, key []byte, client *Client) http.Handler {
	t.Helper()
	provider, err := NewOAuthCredentialProvider(OAuthCredentialProviderConfig{Store: store, AuthorizationKey: key})
	require.NoError(t, err)
	return NewHandler(client, WithOAuth(provider), WithPrincipalResolver(func(*http.Request) (agents.Principal, error) { return agents.Principal{Namespace: "ada"}, nil }))
}

// connectGmail starts ada's browser attempt for gmail, returning its state
// and cookie.
func connectGmail(t *testing.T, handler http.Handler) (string, *http.Cookie) {
	t.Helper()
	location, cookie := connectTo(t, handler, "gmail")
	return location.Query().Get("state"), cookie
}

// returnToGmail brings the browser back to gmail's callback with a code.
func returnToGmail(handler http.Handler, state string, cookie *http.Cookie) int {
	return returnTo(handler, "gmail", cookie, url.Values{"code": {"authorization-code"}, "state": {state}})
}

var sharedKey = bytes.Repeat([]byte("k"), 32)

// Nothing is kept between connect and callback: any process with the same
// key finishes an attempt another started.
func TestOAuthCallbackReachesAnyProcessWithTheKey(t *testing.T) {
	tokens, exchanges := stateTokenServer(t)
	_, store := oauthTestProvider(t, tokens.URL)
	started := process(t, store, sharedKey, oauthTestClient(tokens.URL))
	other := process(t, store, sharedKey, oauthTestClient(tokens.URL))

	state, cookie := connectGmail(t, started)
	require.Equal(t, http.StatusOK, returnToGmail(other, state, cookie))
	token, err := store.Load(t.Context(), principal.Principal{Namespace: "ada"}, oauthTestKey("gmail", tokens.URL))
	require.NoError(t, err)
	require.Equal(t, "refresh", token.RefreshToken)
	require.EqualValues(t, 1, exchanges.Load())
}

// A process with another key, or with none given, opens no state but its own.
func TestOAuthStateOpensOnlyWithItsKey(t *testing.T) {
	tokens, exchanges := stateTokenServer(t)
	_, store := oauthTestProvider(t, tokens.URL)
	started := process(t, store, nil, oauthTestClient(tokens.URL))
	other := process(t, store, nil, oauthTestClient(tokens.URL))

	state, cookie := connectGmail(t, started)
	require.Equal(t, http.StatusBadRequest, returnToGmail(other, state, cookie))
	require.Equal(t, http.StatusOK, returnToGmail(started, state, cookie))
	require.EqualValues(t, 1, exchanges.Load())
}

// The state is opaque, and any change to it opens nothing.
func TestOAuthStateIsSealed(t *testing.T) {
	tokens, exchanges := stateTokenServer(t)
	_, store := oauthTestProvider(t, tokens.URL)
	handler := process(t, store, sharedKey, oauthTestClient(tokens.URL))

	state, cookie := connectGmail(t, handler)
	sealed, err := base64.RawURLEncoding.DecodeString(state)
	require.NoError(t, err)
	for _, secret := range []string{"ada", "gmail", "pkce", oauthTestKey("gmail", tokens.URL)} {
		require.NotContains(t, string(sealed), secret)
	}

	sealed[len(sealed)-1] ^= 1
	altered := base64.RawURLEncoding.EncodeToString(sealed)
	cookie.Value = stateDigest(altered)
	require.Equal(t, http.StatusBadRequest, returnToGmail(handler, altered, cookie))
	require.Zero(t, exchanges.Load())
}

// An attempt finishes with the server's config as it is at the callback, and
// not at all once the server's client changed: a grant is saved only under the
// client it was issued to.
func TestOAuthAttemptRefusedAfterTheClientChanged(t *testing.T) {
	tokens, exchanges := stateTokenServer(t)
	_, store := oauthTestProvider(t, tokens.URL)
	started := process(t, store, sharedKey, oauthTestClient(tokens.URL))
	changed := oauthTestConfig(tokens.URL)
	changed.ClientID = "another-client"
	other := process(t, store, sharedKey, NewClient(NewInlineStore(
		ServerConfig{Name: "gmail", Endpoint: "https://gmail.example/mcp", Authorization: changed},
	)))

	state, cookie := connectGmail(t, started)
	require.Equal(t, http.StatusBadGateway, returnToGmail(other, state, cookie))
	require.Zero(t, exchanges.Load())
}

func TestAuthorizationKeyMustBeLongEnough(t *testing.T) {
	_, store := oauthTestProvider(t, "")
	_, err := NewOAuthCredentialProvider(OAuthCredentialProviderConfig{Store: store, AuthorizationKey: []byte("short")})
	require.Error(t, err)
}

// A client registered for an attempt is kept as it starts, as its state
// carries no secret; the callback finishes only through that same client.
func TestOAuthRegisteredClientIsKeptAtConnect(t *testing.T) {
	as := newAuthServer(t, false)
	_, store := oauthTestProvider(t, "")
	config := discoveredConfig(as.URL + "/mcp")
	key := OAuthCredentialKey(config)
	handler := process(t, store, sharedKey, NewClient(NewInlineStore(config)))

	location, cookie := connectTo(t, handler, "notes")
	client, err := store.LoadOAuthClient(t.Context(), principal.Principal{Namespace: "ada"}, key)
	require.NoError(t, err)
	require.Equal(t, "registered-1", client.ClientID)

	// Another attempt's registration replaced it before the callback.
	require.NoError(t, store.SaveOAuthClient(t.Context(), principal.Principal{Namespace: "ada"}, key, &OAuthClient{ClientID: "registered-2", TokenURL: as.URL + "/token"}))
	query := url.Values{"code": {"authorization-code"}, "state": {location.Query().Get("state")}}
	require.Equal(t, http.StatusBadGateway, returnTo(handler, "notes", cookie, query))
	require.Zero(t, as.exchanges.Load())
}
