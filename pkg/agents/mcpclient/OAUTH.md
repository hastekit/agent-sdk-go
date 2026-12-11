# Persisted MCP credentials

MCP connection definitions and tokens have separate stores:

- The client's definitions, from its `Store`, hold server endpoints and OAuth
  application settings.
- `CredentialStore` holds tokens under **namespace + credential key**. The key,
  `OAuthCredentialKey(config)`, binds the definition's owner (no namespace, or
  the namespace that owns it), its server name, and the OAuth client ID and token URL (for
  discovered endpoints, the MCP endpoint instead). Treat it as an opaque string;
  pass it to `CredentialStore.Delete` to disconnect an account. For servers whose
  endpoints are discovered, the same store also keeps the OAuth client the grant
  was issued to (`OAuthClientStore`, which `FileCredentialStore` implements).

The client passes the current server configuration to the credential provider.
The HTTP handler reads OAuth settings from the same client by server name and
authenticated namespace. There is no registration map to keep synchronized,
and connecting an account does not require listing tools first.

```go
gmail := mcpclient.ServerConfig{
    Name: "gmail",
    Endpoint: "https://gmailmcp.googleapis.com/mcp/v1",
    Transport: mcpclient.TransportStreamableHTTP,
    ToolPrefix: "gmail__",
    Authorization: &mcpclient.OAuthConfig{
        ClientID: os.Getenv("GMAIL_CLIENT_ID"),
        ClientSecret: os.Getenv("GMAIL_CLIENT_SECRET"),
        RedirectURL: "http://localhost:8070/api/agui/mcp/gmail/callback",
        AuthURL: "https://accounts.google.com/o/oauth2/v2/auth",
        TokenURL: "https://oauth2.googleapis.com/token",
        Scopes: []string{"https://www.googleapis.com/auth/gmail.readonly"},
        AuthCodeParams: map[string]string{"prompt": "consent"},
    },
}

// Share token refresh coordination between agent execution and browser callbacks.
tokens, err := mcpclient.NewFileCredentialStore("./data/mcp-credentials")
if err != nil {
    return err
}
defer tokens.Close()
provider, err := mcpclient.NewOAuthCredentialProvider(mcpclient.OAuthCredentialProviderConfig{
    Store: tokens,
    // The same 32+ random bytes in every process, so a callback may reach any.
    AuthorizationKey: authorizationKey,
})
if err != nil {
    return err
}
client := mcpclient.NewClient(mcpclient.NewInlineStore(gmail),
    mcpclient.WithCredentials(provider),
)
```

Give `client` to the agent's `MCPClient` option, then mount the same client.
The handler finds Gmail's OAuth settings among the client's servers:

```go
handler := web.Handler(registry,
    agui.WithNamespaceResolver(authenticatedNamespace),
    agui.WithMCPClient(client, mcpclient.WithOAuth(provider)),
)
```

Use the same authenticated namespace and principal for agent runs and HTTP
requests (`agui.WithPrincipalResolver`), so a store or credential provider sees
the same scope when the user connects as when a run connects. Tokens are stored
by namespace. For the standalone handler, use `NewHandler(client,
WithNamespaceResolver(...), WithPrincipalResolver(...), WithOAuth(provider))`
and mount it with `http.StripPrefix`.

Visit `/api/agui/mcp/gmail/connect`. The handler resolves Gmail's OAuth config,
creates expiring browser-bound state and an S256 PKCE challenge, then redirects
to consent. The callback checks the cookie, namespace, server, and state,
exchanges the code, and persists refreshable credentials. Subsequent agent runs
resolve those tokens automatically. Missing credentials become an authentication
connector status before opening an MCP connection or using cached tools.

Register the full callback URL in the OAuth application.

### Apps that authenticate with headers

A navigation sends cookies but not an `Authorization` header, so an app whose
API authenticates with headers cannot visit `/connect` or receive the callback
there. It starts consent from a script and finishes it the same way:

1. Set the definition's `RedirectURL` to a page of the app's own.
2. `GET /mcp/{server}/connect` with `Accept: application/json` and the app's
   usual headers. The handler answers `{"authorizationUrl": "..."}` instead of
   redirecting, and sets no cookie; open that URL, in a popup for example.
3. The authorization server sends the browser to the app's page with `code`,
   `state` and possibly `iss` (or `error`). The page hands them to the app, which
   sends `POST /mcp/{server}/callback` with `{"state", "code", "iss"}`, or
   `{"state", "error"}`, authenticated as usual. The handler answers 204 when
   the account is connected.

The attempt must be the authenticated user's own, which binds it to its user
without the browser cookie. An attempt started this way never finishes through
the GET callback. Hand the response only to the app's own origin: the page can
use a `BroadcastChannel`, which is same-origin.

## Discovery and dynamic client registration

Most MCP servers publish their authorization server, and most of those accept
client registration. For them, `RedirectURL` is the only OAuth setting a
definition needs:

```go
Authorization: &mcpclient.OAuthConfig{
    RedirectURL: "http://localhost:8070/api/agui/mcp/notes/callback",
}
```

Connecting then discovers the authorization server first, with the MCP Go
SDK's metadata functions (`oauthex` and `auth.GetAuthServerMetadata`). From
the server's answer to an unauthenticated request it finds the protected
resource metadata (RFC 9728, falling back to the well-known URLs), then the
authorization server's metadata (RFC 8414), and registers a public client
there (RFC 7591) with the callback as its redirect URI. The authorization
itself is the same flow every server uses: the authorization code grant with
PKCE, here also with the `resource` indicator (RFC 8707) and the scopes the
server asks for. It checks the `iss` the authorization server returns
(RFC 9207), and requests `offline_access` when offered.

The registered client and the discovered endpoints are kept in the credential
store beside the grant. Runs refresh through them, and connecting again reuses
the registration; if the authorization server no longer recognizes it, the next
connect registers again. Deleting the definition forgets both.

Set `ClientID` (and `ClientSecret`) to use your own OAuth application with the
discovered endpoints, and `Scopes` to override the ones the server asks for.
Set `AuthURL` and `TokenURL` only for servers that publish no metadata, such as
the Gmail example above. Those need a `ClientID`, and skip discovery: the same
flow runs against exactly those endpoints. A server with neither registration nor
a configured client cannot be connected, and `/connect` says so before
redirecting anywhere. The sample in
`samples/new/main.go` reads `GMAIL_CLIENT_ID`, `GMAIL_CLIENT_SECRET`, and optionally
`SAMPLE_NAMESPACE`; its default namespace is `default`.

## A server's own credentials provider

A server defined in code can carry a `CredentialsProvider` of its own, which
gives that server's credentials in place of the client's provider, as each of
the MCP Go SDK's transports takes an OAuth handler of its own. Use it for a
server whose tokens come from somewhere the client's provider knows nothing
about, such as a token service of the host's own. Servers with providers of
their own mix with OAuth servers, static tokens in `Headers`, and open servers,
in one client:

```go
// platformTokens gives each user's token for the platform's servers, from the
// host's own token service.
type platformTokens struct{ tokens *TokenService }

func (p *platformTokens) Resolve(ctx context.Context, namespace string, server mcpclient.ServerConfig, _ map[string]any) (*mcpclient.Credential, error) {
    source, err := p.tokens.ForUser(ctx, namespace, server.Endpoint) // an oauth2.TokenSource
    if errors.Is(err, ErrNotSignedIn) {
        // The server reports itself not connected, for the user to sign in.
        return nil, agents.NewToolsetError(agents.ToolsetErrorAuth, err)
    }
    if err != nil {
        return nil, err
    }
    return &mcpclient.Credential{Principal: namespace, TokenSource: source}, nil
}

client := mcpclient.NewClient(mcpclient.NewInlineStore(
    // Its own provider.
    mcpclient.ServerConfig{Name: "planner", Endpoint: "https://mcp.example.com/planner/mcp", CredentialsProvider: &platformTokens{tokens}},
    // Connected by each user, through the client's provider.
    mcpclient.ServerConfig{Name: "gmail", Endpoint: "https://gmailmcp.googleapis.com/mcp/v1", Authorization: gmailOAuth},
    // A static token.
    mcpclient.ServerConfig{Name: "search", Endpoint: "https://search.example/mcp", Headers: map[string]string{"Authorization": "Bearer " + os.Getenv("SEARCH_TOKEN")}},
    // Open.
    mcpclient.ServerConfig{Name: "docs", Endpoint: "https://docs.example/mcp"},
), mcpclient.WithCredentials(oauth))
```

`Resolve` runs before the connection opens, so an authentication toolset error
reports the server as not connected rather than failing the run. The token
source is asked for a token on every request the connection makes, and pooled
connections outlive the run that opened them, so it must renew its own tokens
and never depend on the run's context. Only the namespace crosses into a run;
the provider resolves the rest wherever the run does, a durable worker or a
routine included. Keep the user's own token from reaching the server, as the
MCP authorization spec's no-passthrough rule requires: give it a token minted
for it.

It is for definitions given to `NewInlineStore` alone. The field is never
JSON, so no file or database definition carries one, and a namespace's own
definition that sets one is invalid, since its endpoint is the user's choice. It needs an HTTP transport, as a stdio server has no request to
put a token on, and a definition sets at most one of `Authorization`,
`UseCredentials` and `CredentialsProvider`. Connections are pooled by the
provider whose tokens they carry, told apart by its type and pointer, and by
principal as for every server: give each provider a pointer of its own, as
above, rather than a `CredentialProviderFn` closure.

## Persistence and deployment

File credential persistence uses private directories/files and atomic writes.
Tokens are plaintext on disk: place the directory on appropriately protected
storage. The provider reloads tokens per request, refreshes expired credentials,
and saves rotated refresh tokens before returning them. One shared provider
coordinates refresh and callback writes in one process. Multi-process deployments
need a credential store that implements `CredentialUpdater`, so concurrent
refreshes of one grant rotate its refresh token once.

Nothing is kept while an authorization is in progress. `/connect` seals the
attempt (the PKCE verifier, its expiry, and for a server whose endpoints are
discovered, the client, endpoints, resource and issuer) into the OAuth `state`
with AES-GCM, under a key derived from `AuthorizationKey`, bound to the
namespace and server that started it. The authorization server hands the state
back unchanged, and any process with the same key opens it at the callback, so
the callback may reach any replica and survives restarts. Give every process
the same key, at least 32 random bytes, and keep it as secret as the tokens;
changing it fails only the attempts in progress. Without one, each provider
makes its own: callbacks must then reach the process that started them.

An attempt expires after ten minutes, and the state never carries a client
secret: the callback takes it from the definition, or from the registered
client, which is kept as `/connect` registers it. The state is not used up by
its callback; a replayed callback brings back a code the authorization server
has already exchanged, which it refuses.

The callback exchanges the code with the definition as it is then, and refuses
the attempt if the definition's client ID or token URL changed since it started
(its `OAuthCredentialKey` did). A grant is
never reused by a different definition that takes the same name, and changing a
definition's client ID or token URL requires the user to reconnect; the old record
is left in the credential store for the application to clean up. Other edits keep
the grant. OAuth URLs require HTTPS. Only definitions no namespace owns
may use loopback HTTP URLs for local development.

Namespace-owned definitions must use public addresses for the MCP endpoint and the
token URL, the two URLs this process requests; discovered metadata, registration
and token URLs are held to the same rule as they are requested. The authorization and callback URLs
are browser navigations and follow the HTTPS-or-loopback rule, so a local callback
works during development. Token exchange and refresh validate DNS results and
dial vetted public IPs directly, bypassing environment proxies. Redirects must
stay on the same origin. A provider's custom `HTTPClient` applies only to
definitions no namespace owns; a namespace's own always use the protected transport. See the
[configuration security rules](CATALOG.md#connector-http-api) for details.

## Custom credential providers

Implement `CredentialProvider.Resolve(ctx, namespace, connector, runContext)` and
return a token source and stable principal. Set `UseCredentials: true` on the
relevant `ServerConfig` (a namespace's own cannot set it, so a
user's endpoint never receives application credentials), and pass `mcpclient.WithCredentials(provider)` to
`NewClient`. Custom providers need no OAuth routes. Credentials stay out of agent
run state and durable histories; `ServerConfig.Authorization` contains the current
OAuth settings when present.
