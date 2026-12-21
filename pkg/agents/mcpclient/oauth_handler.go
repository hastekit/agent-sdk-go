package mcpclient

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/principal"

	"golang.org/x/oauth2"
)

// How the user connects an account to an OAuth server:
//
//  1. GET /{server}/connect starts an authorization attempt and sends the
//     browser to the authorization server (or, for a script, returns the URL).
//  2. The authorization server sends the browser back to the callback with a
//     code: GET /{server}/callback, or POST /{server}/callback relayed by a
//     page of the app's own.
//  3. The callback finishes the attempt: the code is exchanged for a grant,
//     which is saved to the credential store under the namespace.
//
// Runs never authorize: OAuthCredentialProvider.Resolve only reads the stored
// grant, and reports a server without one as needing authorization.
//
// Every server is authorized the same way: the authorization code grant with
// PKCE, started by start and finished by exchange. A config that names its
// authorization and token URLs is used as it is. One that names neither has
// them discovered first (see discoverAuthorization), and is authorized through
// the config's client, else the one an earlier authorization registered, else
// one registered now; its grant is bound to the MCP server (RFC 8707), and the
// client is kept with it, as refreshing the grant needs it.
//
// Between connect and callback the attempt is kept nowhere: it travels in the
// OAuth state, sealed (see oauth_state.go), so the callback may reach any
// process that shares the provider's AuthorizationKey.

const oauthStateLifetime = 10 * time.Minute

// authorizationAttempt is a started authorization: what the callback needs to
// exchange the code it brings back, sealed into the OAuth state. It carries no
// client secret: the callback reads it from the config, or from the stored
// registration (see clientSecret).
type authorizationAttempt struct {
	// GrantKey is the server's grant key when the attempt started: it
	// finishes only if the server's still is, so the grant goes to the client
	// and token URL it was issued through.
	GrantKey string `json:"key"`
	Verifier string `json:"pkce"`
	// Expires is when the attempt can no longer finish, in Unix seconds.
	Expires int64 `json:"exp"`
	// StartedByBrowser marks an attempt a navigation started, which set the
	// cookie the GET callback checks. One a script started finishes only
	// through the authenticated POST callback.
	StartedByBrowser bool `json:"browser,omitempty"`

	// The rest are set when the authorization server was discovered.

	// Client is the client and endpoints discovery chose, kept with the grant.
	Client *OAuthClient `json:"client,omitempty"`
	// Resource binds the grant to the MCP server (RFC 8707).
	Resource string `json:"resource,omitempty"`
	// Issuer is the authorization server's, which an "iss" in its response
	// must match (RFC 9207); IssRequired when it always sends one.
	Issuer      string `json:"iss,omitempty"`
	IssRequired bool   `json:"issRequired,omitempty"`
}

// oauth2Config is the client and endpoints the attempt authorizes through:
// those discovery chose, with secret, else the server's config.
func (a authorizationAttempt) oauth2Config(server oauthServer, secret string) oauth2.Config {
	if a.Client == nil {
		return server.oauth
	}
	config := a.Client.oauth2Config(server.oauth.RedirectURL)
	config.ClientSecret = secret
	return config
}

// oauthHandler runs authorizations; grants go to the provider's credential
// store, and attempts are sealed into their OAuth states.
type oauthHandler struct {
	provider *OAuthCredentialProvider
	client   *Client
	who      func(*http.Request) (agents.Principal, error)
}

// resolveServer authenticates the requester and finds the OAuth server the
// path names, before any OAuth input is read.
func (h *oauthHandler) resolveServer(w http.ResponseWriter, r *http.Request) (principal.Principal, oauthServer, bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	who, err := h.who(r)
	if err != nil {
		http.Error(w, "Unable to resolve authenticated namespace", http.StatusForbidden)
		return principal.Principal{}, oauthServer{}, false
	}

	resolved, err := h.client.listServerConfigs(r.Context(), who)
	if err != nil {
		http.Error(w, "Unable to read MCP configuration", http.StatusInternalServerError)
		return principal.Principal{}, oauthServer{}, false
	}

	config, ok := resolved.configs[r.PathValue("server")]
	if !ok || config.Authorization == nil {
		http.NotFound(w, r)
		return principal.Principal{}, oauthServer{}, false
	}

	server, err := newOAuthServer(config)
	if err != nil {
		http.Error(w, "Invalid MCP OAuth configuration", http.StatusInternalServerError)
		return principal.Principal{}, oauthServer{}, false
	}

	return who, server, true
}

// connect starts an authorization attempt and redirects the browser to consent.
// A request that accepts JSON, a script's rather than a navigation's, gets
// {"authorizationUrl": ...} instead: an app whose API authenticates with
// headers, which a navigation cannot send, opens that URL itself and finishes
// through POST /{server}/callback.
func (h *oauthHandler) connect(w http.ResponseWriter, r *http.Request) {
	who, server, ok := h.resolveServer(w, r)
	if !ok {
		return
	}
	name := r.PathValue("server")

	startedByBrowser := !acceptsJSON(r)
	state, authURL, err := h.start(r.Context(), who, name, server, startedByBrowser)
	if err != nil {
		// Discovery and registration errors can carry the servers' response bodies: log, don't echo.
		slog.WarnContext(r.Context(), "MCP OAuth could not start", slog.String("server", name), slog.Any("error", err))
		http.Error(w, "Unable to start sign-in: the MCP server's authorization could not be discovered, or no client could be registered with it", http.StatusBadGateway)
		return
	}

	if !startedByBrowser {
		// The authenticated POST callback binds the attempt to its user; no cookie is needed.
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"authorizationUrl": authURL})
		return
	}
	// A per-server HttpOnly cookie keeps another browser from finishing this attempt.
	http.SetCookie(w, authorizationCookie(name, server.oauth.RedirectURL, stateDigest(state)))
	http.Redirect(w, r, authURL, http.StatusFound)
}

// acceptsJSON tells a script's request from a navigation, which asks for HTML.
func acceptsJSON(r *http.Request) bool {
	for _, accepted := range strings.Split(r.Header.Get("Accept"), ",") {
		mediaType, _, _ := strings.Cut(accepted, ";")
		if strings.EqualFold(strings.TrimSpace(mediaType), "application/json") {
			return true
		}
	}
	return false
}

// start starts the authorization code grant with PKCE for server, discovering
// its authorization server first when its config names none. It returns the
// state the attempt is sealed into, and the URL to send the user to.
func (h *oauthHandler) start(ctx context.Context, who principal.Principal, name string, server oauthServer, startedByBrowser bool) (state, authURL string, err error) {
	attempt := authorizationAttempt{
		GrantKey:         server.grantKey,
		Verifier:         oauth2.GenerateVerifier(),
		Expires:          time.Now().Add(oauthStateLifetime).Unix(),
		StartedByBrowser: startedByBrowser,
	}
	if server.requiresDiscovery {
		if attempt, err = h.discover(ctx, who, server, attempt); err != nil {
			return "", "", err
		}
	}
	if state, err = h.provider.states.seal(who.Namespace, name, attempt); err != nil {
		return "", "", err
	}
	options := append(server.authCodeOptions(), oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(attempt.Verifier))
	if attempt.Resource != "" {
		options = append(options, oauth2.SetAuthURLParam("resource", attempt.Resource))
	}
	// The authorization URL needs no secret.
	oauth := attempt.oauth2Config(server, "")
	return state, oauth.AuthCodeURL(state, options...), nil
}

// discover fills in the attempt's authorization server, the scopes to ask
// for (the config's, else those the MCP server asks for), and the client to
// authorize through.
func (h *oauthHandler) discover(ctx context.Context, who principal.Principal, server oauthServer, attempt authorizationAttempt) (authorizationAttempt, error) {
	clients, err := h.provider.clientStore()
	if err != nil {
		return attempt, err
	}
	ctx, cancel := context.WithTimeout(ctx, h.provider.timeout)
	defer cancel()
	httpClient := h.provider.httpClient(server)
	found, err := discoverAuthorization(ctx, httpClient, server.endpoint)
	if err != nil {
		return attempt, err
	}

	client, registered, err := h.discoveredClient(ctx, clients, who, server, found, httpClient)
	if err != nil {
		return attempt, err
	}
	scopes := slices.Clone(server.oauth.Scopes)
	if len(scopes) == 0 {
		scopes = found.scopes
	}
	// Ask for a refresh token where the authorization server issues them by scope.
	if slices.Contains(found.meta.ScopesSupported, "offline_access") && !slices.Contains(scopes, "offline_access") {
		scopes = append(scopes, "offline_access")
	}
	client.AuthURL, client.TokenURL, client.Scopes = found.meta.AuthorizationEndpoint, found.meta.TokenEndpoint, scopes
	if registered {
		// Kept now, as the state carries no secret: the callback reads it from
		// here, and an attempt never finished leaves a client the next reuses.
		if err := clients.SaveOAuthClient(ctx, who, server.grantKey, client); err != nil {
			return attempt, err
		}
	}

	sealed := *client
	sealed.ClientSecret = ""
	attempt.Client = &sealed
	attempt.Resource = found.resource
	attempt.Issuer, attempt.IssRequired = found.meta.Issuer, found.meta.AuthorizationResponseIssParameterSupported
	return attempt, nil
}

// discoveredClient is the client to authorize through at a discovered
// authorization server: the config's own, else the one an earlier attempt
// registered, else one registered now.
func (h *oauthHandler) discoveredClient(ctx context.Context, clients OAuthClientStore, who principal.Principal, server oauthServer, found discoveredAuthorization, httpClient *http.Client) (client *OAuthClient, registered bool, err error) {
	if server.oauth.ClientID != "" {
		style := server.oauth.Endpoint.AuthStyle
		if style == oauth2.AuthStyleAutoDetect {
			style = preferredAuthStyle(found.meta.TokenEndpointAuthMethodsSupported)
		}
		return &OAuthClient{ClientID: server.oauth.ClientID, ClientSecret: server.oauth.ClientSecret, AuthStyle: style}, false, nil
	}
	client, err = clients.LoadOAuthClient(ctx, who, server.grantKey)
	switch {
	case err == nil:
		return client, false, nil
	case !errors.Is(err, ErrCredentialNotFound):
		return nil, false, err
	}
	client, err = registerClient(ctx, httpClient, found.meta, server.oauth.RedirectURL)
	return client, err == nil, err
}

// clientSecret is the secret of the client a discovered attempt authorizes
// through, which its state does not carry: the config's, for the config's
// client, else the stored registration's, which must still be that client.
func (h *oauthHandler) clientSecret(ctx context.Context, who principal.Principal, server oauthServer, client *OAuthClient) (string, error) {
	if client == nil {
		return "", nil
	}
	if client.ClientID == server.oauth.ClientID {
		return server.oauth.ClientSecret, nil
	}
	clients, err := h.provider.clientStore()
	if err != nil {
		return "", err
	}
	stored, err := clients.LoadOAuthClient(ctx, who, server.grantKey)
	if err != nil {
		return "", err
	}
	if stored.ClientID != client.ClientID {
		return "", errors.New("the client the authorization started through was replaced since")
	}
	return stored.ClientSecret, nil
}

// exchange trades the code the callback brought back for a grant to server,
// as its config is now, and saves it under the namespace, with the client it
// was issued to when that was discovered.
func (h *oauthHandler) exchange(ctx context.Context, who principal.Principal, server oauthServer, attempt authorizationAttempt, response authorizationResponse) error {
	if attempt.GrantKey != server.grantKey {
		return errors.New("the server's OAuth client or token URL changed since the authorization started")
	}
	if err := attempt.checkIssuer(response.Iss); err != nil {
		return err
	}
	// Hold the grant's lock so a refresh running now cannot overwrite the new grant.
	lock := h.provider.grantLock(who, server.grantKey)
	lock.Lock()
	defer lock.Unlock()
	ctx, cancel := h.provider.tokenContext(ctx, server)
	defer cancel()

	secret, err := h.clientSecret(ctx, who, server, attempt.Client)
	if err != nil {
		return err
	}
	options := []oauth2.AuthCodeOption{oauth2.VerifierOption(attempt.Verifier)}
	if attempt.Resource != "" {
		options = append(options, oauth2.SetAuthURLParam("resource", attempt.Resource))
	}
	oauth := attempt.oauth2Config(server, secret)
	token, err := oauth.Exchange(ctx, response.Code, options...)
	if err != nil {
		var refused *oauth2.RetrieveError
		if attempt.Client != nil && attempt.Client.ClientID != server.oauth.ClientID && errors.As(err, &refused) && refused.ErrorCode == "invalid_client" {
			// The authorization server no longer knows the client registered
			// for it: forget it, so the next attempt registers again.
			if clients, storeErr := h.provider.clientStore(); storeErr == nil {
				_ = clients.DeleteOAuthClient(ctx, who, server.grantKey)
			}
		}
		return err
	}

	// The client is saved first: the grant is what marks the account
	// connected, and using it needs the client.
	if attempt.Client != nil {
		clients, err := h.provider.clientStore()
		if err != nil {
			return err
		}
		client := *attempt.Client
		client.ClientSecret = secret
		if err := clients.SaveOAuthClient(ctx, who, server.grantKey, &client); err != nil {
			return err
		}
	}
	// A new authorization replaces the account: keep none of the old grant.
	return h.provider.store.Save(ctx, who, server.grantKey, token)
}

// checkIssuer holds a discovered authorization server's response to RFC
// 9207: an "iss" must be its issuer, and one that always sends it must have.
// Configured endpoints name no issuer to check.
func (a authorizationAttempt) checkIssuer(iss string) error {
	switch {
	case a.Issuer == "":
		return nil
	case iss == "" && a.IssRequired:
		return errors.New("the authorization response names no issuer")
	case iss != "" && iss != a.Issuer:
		return errors.New("the authorization response is from another issuer")
	}
	return nil
}

// callback finishes a browser's attempt once the cookie, the requester and the
// server all match the one that started it. Each attempt finishes once.
func (h *oauthHandler) callback(w http.ResponseWriter, r *http.Request) {
	who, server, ok := h.resolveServer(w, r)
	if !ok {
		return
	}
	name, state := r.PathValue("server"), r.URL.Query().Get("state")
	cookie, err := r.Cookie(authorizationCookie(name, server.oauth.RedirectURL, "").Name)
	if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(stateDigest(state))) != 1 {
		http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
		return
	}

	// Only an attempt a navigation started set this browser's cookie.
	attempt, ok := h.open(w, who, name, state, true)
	if !ok {
		return
	}
	cookie = authorizationCookie(name, server.oauth.RedirectURL, "")
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
	query := r.URL.Query()
	if !h.finish(w, r, who, server, attempt, authorizationResponse{State: state, Code: query.Get("code"), Iss: query.Get("iss"), Error: query.Get("error")}) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("MCP account connected. Return to the chat and send your request again."))
}

// authorizationResponse is what the authorization server sent the browser
// back with, relayed by a page of the app's own.
type authorizationResponse struct {
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
	Iss   string `json:"iss,omitempty"`
	Error string `json:"error,omitempty"`
}

// complete finishes an attempt from the authorization server's response,
// relayed by the app: POST /{server}/callback with {"state", "code", "iss"},
// or {"state", "error"} when consent was refused. The request authenticates
// like any other, and the attempt must be the same user's, which binds it to
// its user without the browser cookie a navigation's callback needs.
func (h *oauthHandler) complete(w http.ResponseWriter, r *http.Request) {
	who, server, ok := h.resolveServer(w, r)
	if !ok {
		return
	}
	var response authorizationResponse
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&response); err != nil || response.State == "" {
		http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
		return
	}
	attempt, ok := h.open(w, who, r.PathValue("server"), response.State, false)
	if !ok {
		return
	}
	if !h.finish(w, r, who, server, attempt, response) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// open is the attempt state seals, if the authenticated requester started it
// at server and it has not expired. A navigation's callback passes
// fromBrowser, accepting only attempts that set its cookie. It answers the
// request itself when there is no such attempt.
//
// An attempt is not used up: replaying a callback brings back a code the
// authorization server has already exchanged, which it refuses.
func (h *oauthHandler) open(w http.ResponseWriter, who principal.Principal, server, state string, fromBrowser bool) (authorizationAttempt, bool) {
	attempt, err := h.provider.states.open(who.Namespace, server, state)
	if err != nil || time.Now().Unix() >= attempt.Expires || (fromBrowser && !attempt.StartedByBrowser) {
		http.Error(w, "OAuth authorization expired or does not match this user", http.StatusBadRequest)
		return authorizationAttempt{}, false
	}
	return attempt, true
}

// finish exchanges a consumed attempt's code, answering the request itself
// when it fails: when the user did not grant access (the response's Error),
// or the exchange fails.
func (h *oauthHandler) finish(w http.ResponseWriter, r *http.Request, who principal.Principal, server oauthServer, attempt authorizationAttempt, response authorizationResponse) bool {
	if response.Error != "" || response.Code == "" {
		http.Error(w, "OAuth authorization was not granted; start again to connect", http.StatusBadRequest)
		return false
	}
	if err := h.exchange(r.Context(), who, server, attempt, response); err != nil {
		// Never propagate OAuth response bodies: providers may echo sensitive values in them.
		slog.WarnContext(r.Context(), "MCP OAuth could not complete", slog.String("server", r.PathValue("server")), slog.Any("error", err))
		http.Error(w, "OAuth token exchange failed; start again to connect", http.StatusBadGateway)
		return false
	}
	return true
}

// authorizationCookie confines OAuth state to the configured callback path and browser session.
func authorizationCookie(server, redirectURL, state string) *http.Cookie {
	digest := sha256.Sum256([]byte(server))
	callback, _ := url.Parse(redirectURL)
	return &http.Cookie{
		Name: "hastekit_mcp_oauth_" + hex.EncodeToString(digest[:8]), Value: state,
		Path: callback.Path, HttpOnly: true, Secure: callback.Scheme == "https",
		SameSite: http.SameSiteLaxMode, MaxAge: int(oauthStateLifetime.Seconds()),
	}
}
