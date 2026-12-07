package mcpclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"golang.org/x/oauth2"
)

// OAuthCredentialProviderConfig configures shared persistence and token request settings.
// OAuth application settings come from each ServerConfig, not a provider registry.
type OAuthCredentialProviderConfig struct {
	Store CredentialStore

	// HTTPClient carries trusted transport settings for the token requests of
	// servers no namespace owns. A namespace's own servers always use the
	// SDK's public-network transport, without proxies.
	HTTPClient *http.Client
	// TokenTimeout defaults to 30 seconds and bounds each exchange or refresh.
	TokenTimeout time.Duration
	// AuthorizationKey, at least 32 random bytes, seals each authorization
	// in progress into its OAuth state, so nothing is kept between connect
	// and callback. Give every process the same key, and a callback may
	// reach any of them. Without one, the provider makes a key of its own:
	// callbacks must then reach the process that started the attempt, and a
	// restart fails the attempts in progress.
	AuthorizationKey []byte
}

// OAuthCredentialProvider gives runs the OAuth grants users connected, through
// the handler's connect and callback routes, to servers whose config sets
// Authorization. Grants are kept in a CredentialStore by namespace and
// OAuthCredentialKey, and every refresh is saved. Share one provider per
// process, between the client and the handler. Multiple processes need a
// store that implements CredentialUpdater, which serializes refresh-token
// rotation across them, and the same AuthorizationKey, so a callback may reach
// any of them; FileCredentialStore is for local use.
type OAuthCredentialProvider struct {
	*grantKeeper
	states *stateSealer
}

var _ CredentialProvider = (*OAuthCredentialProvider)(nil)

// NewOAuthCredentialProvider creates shared token persistence and refresh coordination.
func NewOAuthCredentialProvider(cfg OAuthCredentialProviderConfig) (*OAuthCredentialProvider, error) {
	// Credentials must never fall back to an anonymous connection due to missing persistence.
	if cfg.Store == nil {
		return nil, errors.New("MCP OAuth requires a credential store")
	}

	states, err := newStateSealer(cfg.AuthorizationKey)
	if err != nil {
		return nil, err
	}
	// Configuration is supplied with each resolution; the provider owns only credentials.
	return &OAuthCredentialProvider{grantKeeper: newGrantKeeper(cfg.Store, cfg.HTTPClient, cfg.TokenTimeout), states: states}, nil
}

// OAuthCredentialKey names the stored grant for one connector definition; it is the
// key OAuthCredentialProvider passes to CredentialStore alongside the namespace.
// It binds the definition's owner (no namespace, or the one that owns it), its name, and the
// OAuth client and token endpoint that issued the grant. A token therefore never
// reaches a different definition that reuses the name, and a refresh token is never
// sent through a different client or token endpoint: changing either requires the
// user to reconnect. Pass it to CredentialStore.Delete to disconnect an account.
//
// A definition that requires discovery is bound to its MCP endpoint instead of
// a token endpoint it does not name: the endpoint decides which authorization
// server, and which registered client, issue its grants.
func OAuthCredentialKey(config ServerConfig) string {
	var clientID, tokenURL string
	requiresDiscovery := false
	if config.Authorization != nil {
		clientID, tokenURL = config.Authorization.ClientID, config.Authorization.TokenURL
		requiresDiscovery = config.Authorization.requiresDiscovery()
	}
	return oauthCredentialKey(config.Namespace != "", config.Name, clientID, tokenURL, requiresDiscovery, config.Endpoint)
}

// oauthCredentialKey is unambiguous because server names cannot contain path
// separators. Its parts are persisted, so they never change: "global", "user"
// and "discovered" name what a grant was issued for, not current terms.
func oauthCredentialKey(namespaceOwned bool, name, clientID, tokenURL string, requiresDiscovery bool, endpoint string) string {
	scope := "global"
	if namespaceOwned {
		scope = "user"
	}
	data, _ := json.Marshal([2]string{clientID, tokenURL})
	if requiresDiscovery {
		data, _ = json.Marshal([3]string{"discovered", clientID, endpoint})
	}
	digest := sha256.Sum256(data)
	return scope + "/" + name + "/" + hex.EncodeToString(digest[:8])
}

// Resolve gives the token source for namespace's grant to config's server. The
// namespace comes from the agent, never from the free-form run context, and
// tokens stay out of serializable run state. A namespace that has not
// connected an account gets an auth error, which the connector's status
// reports as needing authorization.
func (p *OAuthCredentialProvider) Resolve(ctx context.Context, namespace string, config ServerConfig, runContext map[string]any) (*Credential, error) {
	if p == nil {
		return nil, errors.New("MCP OAuth credential provider is nil")
	}
	server, err := newOAuthServer(config)
	if err != nil {
		return nil, err
	}
	// A namespace's own server only ever serves that namespace.
	if config.Namespace != "" && config.Namespace != namespace {
		return nil, agents.NewToolsetError(agents.ToolsetErrorAuth, errors.New("MCP server belongs to another namespace"))
	}
	if _, err := credentialKey(namespace, server.grantKey); err != nil {
		return nil, agents.NewToolsetError(agents.ToolsetErrorAuth, err)
	}

	// Find a disconnected account before opening a session or serving a cached listing.
	if _, err := p.store.Load(ctx, namespace, server.grantKey); err != nil {
		if errors.Is(err, ErrCredentialNotFound) {
			return nil, agents.NewToolsetError(agents.ToolsetErrorAuth, err)
		}
		return nil, err
	}
	if server, err = p.withStoredClient(ctx, namespace, server); err != nil {
		if errors.Is(err, ErrCredentialNotFound) {
			return nil, agents.NewToolsetError(agents.ToolsetErrorAuth, err)
		}
		return nil, err
	}
	return &Credential{
		Principal:   namespace,
		TokenSource: &persistedTokenSource{provider: p, namespace: namespace, server: server},
	}, nil
}

// Disconnect forgets namespace's OAuth grant for config, and the client
// registered for it when the server's metadata was discovered. A host removing
// one of a namespace's servers calls it first, so no orphaned token remains.
// A config without Authorization has nothing to forget.
func (p *OAuthCredentialProvider) Disconnect(ctx context.Context, namespace string, config ServerConfig) error {
	if config.Authorization == nil {
		return nil
	}
	key := OAuthCredentialKey(config)
	lock := p.grantLock(namespace, key)
	lock.Lock()
	defer lock.Unlock()
	if err := p.store.Delete(ctx, namespace, key); err != nil {
		return err
	}
	if clients, ok := p.store.(OAuthClientStore); ok {
		return clients.DeleteOAuthClient(ctx, namespace, key)
	}
	return nil
}

// clientStore is the credential store's OAuthClientStore, which servers that
// require discovery need.
func (p *OAuthCredentialProvider) clientStore() (OAuthClientStore, error) {
	clients, ok := p.store.(OAuthClientStore)
	if !ok {
		return nil, errors.New("MCP OAuth with discovered endpoints needs a credential store that implements OAuthClientStore")
	}
	return clients, nil
}

// withStoredClient fills in, for a server that requires discovery, the client
// and endpoints its grant was issued through, as the authorization stored
// them. Any other server is returned as it is.
func (p *OAuthCredentialProvider) withStoredClient(ctx context.Context, namespace string, server oauthServer) (oauthServer, error) {
	if !server.requiresDiscovery {
		return server, nil
	}
	clients, err := p.clientStore()
	if err != nil {
		return server, err
	}
	client, err := clients.LoadOAuthClient(ctx, namespace, server.grantKey)
	if err != nil {
		return server, err
	}
	server.oauth = client.oauth2Config(server.oauth.RedirectURL)
	return server, nil
}

// httpClient is what every OAuth request for server goes through: discovery,
// registration, code exchange and token refresh. A namespace's own server
// gets the public-network transport, whatever the provider was given.
func (p *OAuthCredentialProvider) httpClient(server oauthServer) *http.Client {
	if server.namespace != "" {
		return &http.Client{Transport: publicRoundTripper{base: userHTTPTransport}, CheckRedirect: sameOriginRedirect}
	}
	return p.client
}

// tokenContext bounds one token request, and carries server's HTTP client to
// golang.org/x/oauth2. It is not derived from a run's context, as pooled MCP
// connections outlive the run that opened them.
func (p *OAuthCredentialProvider) tokenContext(parent context.Context, server oauthServer) (context.Context, context.CancelFunc) {
	ctx := context.WithValue(parent, oauth2.HTTPClient, p.httpClient(server))
	return context.WithTimeout(ctx, p.timeout)
}

// persistedTokenSource reads namespace's stored grant on every request, so a
// reconnect or another process's refresh applies at once.
type persistedTokenSource struct {
	provider  *OAuthCredentialProvider
	namespace string
	server    oauthServer
}

// Token returns the stored token while it is valid. An expired one is
// refreshed, and a rotated refresh token is saved before it is returned.
// Refreshes of one grant are serialized across every source in this process,
// pooled connections included, and across processes when the store is a
// CredentialUpdater.
func (s *persistedTokenSource) Token() (*oauth2.Token, error) {
	p := s.provider
	ctx, cancel := p.tokenContext(context.Background(), s.server)
	defer cancel()
	return p.renew(ctx, s.namespace, s.server.grantKey, (*oauth2.Token).Valid, func(token *oauth2.Token) (*oauth2.Token, error) {
		if token.RefreshToken == "" {
			return nil, errors.New("MCP OAuth token expired; reconnect this account")
		}

		// Never pass on OAuth response bodies: providers may echo sensitive values in them.
		refreshed, err := s.server.oauth.TokenSource(ctx, token).Token()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("MCP OAuth refresh failed; reconnect this account")
		}
		if refreshed.RefreshToken == "" {
			refreshed.RefreshToken = token.RefreshToken
		}
		return refreshed, nil
	})
}

// oauthServer is one server's OAuth settings, resolved from its config for one
// authorization attempt or one token source.
type oauthServer struct {
	// endpoint is the MCP server's own URL.
	endpoint string
	// namespace owns the config; empty when none does.
	namespace string
	// requiresDiscovery is set when the config names neither the authorization
	// nor the token URL: the authorization server is found through the MCP
	// server's metadata, and a client is registered there unless the config
	// names one. Both are kept in the credential store (see OAuthClientStore)
	// once the user authorizes, and read back for every refresh.
	requiresDiscovery bool
	// grantKey names the stored grant, as OAuthCredentialKey does for the config.
	grantKey string
	// oauth is the client, endpoints, scopes and redirect URL.
	oauth oauth2.Config
	// authCodeParams are extra authorization URL parameters, such as prompt=consent.
	authCodeParams map[string]string
}

// authCodeOptions are the config's extra authorization URL parameters, sorted
// so the URL is the same every time. None replaces a parameter the flow sets.
func (s oauthServer) authCodeOptions() []oauth2.AuthCodeOption {
	keys := slices.Sorted(maps.Keys(s.authCodeParams))
	options := make([]oauth2.AuthCodeOption, 0, len(keys))
	for _, key := range keys {
		if !slices.Contains(flowParams, key) {
			options = append(options, oauth2.SetAuthURLParam(key, s.authCodeParams[key]))
		}
	}
	return options
}

// flowParams are the authorization URL parameters the flow sets itself.
var flowParams = []string{"response_type", "client_id", "redirect_uri", "scope", "state", "code_challenge", "code_challenge_method", "resource", "access_type"}

// newOAuthServer checks a server's OAuth config and resolves it for one
// authorization attempt or token source.
func newOAuthServer(config ServerConfig) (oauthServer, error) {
	authorization := config.Authorization
	if authorization == nil {
		return oauthServer{}, errors.New("MCP OAuth requires authorization config")
	}
	requiresDiscovery := authorization.requiresDiscovery()
	switch {
	case !requiresDiscovery && (authorization.AuthURL == "" || authorization.TokenURL == ""):
		return oauthServer{}, errors.New("MCP OAuth needs both an authorization URL and a token URL, or neither to discover them")
	case !requiresDiscovery && strings.TrimSpace(authorization.ClientID) == "":
		return oauthServer{}, errors.New("MCP OAuth with its own endpoints requires a client ID")
	case authorization.ClientSecret != "" && strings.TrimSpace(authorization.ClientID) == "":
		return oauthServer{}, errors.New("MCP OAuth client secret requires a client ID")
	}
	oauth := authorization.oauth2Config()
	urls := []string{config.Endpoint, oauth.RedirectURL}
	if !requiresDiscovery {
		urls = append(urls, oauth.Endpoint.AuthURL, oauth.Endpoint.TokenURL)
	}
	for _, u := range urls {
		if !validOAuthURL(u) {
			return oauthServer{}, fmt.Errorf("MCP OAuth server %q requires HTTPS URLs (HTTP is allowed for loopback only)", config.Name)
		}
	}

	// This process requests only the MCP endpoint and the token URL, so only
	// they could reach internal services. The authorization and redirect URLs
	// are browser navigations, which a loopback callback needs during local
	// development. Discovered URLs are checked as they are requested, by the
	// same transport.
	if config.Namespace != "" {
		for _, u := range []string{config.Endpoint, oauth.Endpoint.TokenURL} {
			if u == "" {
				continue
			}
			if err := validatePublicURL(u); err != nil {
				return oauthServer{}, err
			}
		}
	}
	return oauthServer{
		endpoint:          config.Endpoint,
		namespace:         config.Namespace,
		requiresDiscovery: requiresDiscovery,
		grantKey:          OAuthCredentialKey(config),
		oauth:             oauth,
		authCodeParams:    authorization.AuthCodeParams,
	}, nil
}

// validOAuthURL permits local development without permitting credentials over remote plaintext HTTP.
func validOAuthURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && loopbackHost(u.Hostname())
}

// loopbackHost reports whether host names this machine.
func loopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
