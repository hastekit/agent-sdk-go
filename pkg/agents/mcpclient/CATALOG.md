# MCP configuration stores

All MCP servers are defined by `ServerConfig`. A client reads them from one
`Store`. The SDK has two: `InlineStore`, servers written in code, and
`FileStore`, one JSON config file.

```go
client := mcpclient.NewClient(mcpclient.NewInlineStore(mcpclient.ServerConfig{
    Name:       "docs",
    Endpoint:   "https://example.com/mcp",
    Transport:  mcpclient.TransportStreamableHTTP,
    ToolPrefix: "docs__",
    AlwaysOn:   true, // no run can turn it off
}))

agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name: "Assistant", LLM: model, MCPClient: client,
})
```

`NewInlineStore(configs...)` validates and copies its definitions: each must
leave `Namespace` empty, and an invalid or duplicate one fails every listing.

`NewFileStore(path)` reads one file, re-read on every listing so an edit
appears on the next run:

```json
{
  "servers": [
    {"name": "docs", "endpoint": "https://docs.example/mcp", "transport": "streamable-http", "alwaysOn": true}
  ]
}
```

Unknown fields and a `namespace` in the file are errors. Definitions can hold
secrets (headers, OAuth client secrets), so keep the file readable by its owner
alone. `NewClient(nil)` has no servers.

## Store contract

```go
type Store interface {
    ListServerConfigs(ctx context.Context, who agents.Principal) ([]ServerConfig, error)
}
```

The SDK's stores serve the same servers to every namespace. The run's
principal, which carries its namespace, is passed through so a host's own store, such as one over a
database, can add servers for one namespace. Such a server sets `Namespace` to
that namespace: it is then held to user rules (below). A store that returns
another namespace's server fails the listing. A host that lets users add
servers serves its own write routes, checks each definition with
`ValidateServerConfig` first, and decides which of two same-named servers to
list.

A store error fails the listing. A definition that fails validation, or a name
listed twice, fails only its own connector, so one bad record never locks the
rest out. Servers are taken in the order the store lists them: on a tool-name
clash, the earlier one keeps the name.

`client.Only(servers)` returns a client with only the named servers, each
narrowed by its `ToolFilter`, so an agent can take part of a catalog:

```go
picked := client.Only(map[string]mcpclient.ToolFilter{
    "docs":   {},                                                // all its tools
    "github": {Include: []string{"get_issue", "search_issues"}}, // only these
})
```

Servers the map does not name are dropped, including ones added later. Tool
names are original server names, before any prefix. A tool filter narrows the
server's own `ServerConfig.ToolFilter` and cannot restore a tool it excludes;
per-run `MCPSelection.Tools` narrows further. The narrowing also applies when
tools are called, so a server or tool left out is neither listed nor callable.
Unknown server names are ignored, an empty map leaves no servers, and calling
`Only` on a narrowed client narrows it further. The narrowed client shares the
client's connections and caches.

## Discovery and selection

```go
statuses, tools, err := client.ListTools(ctx, who)

// The optional selection narrows the namespace's own servers for this run.
statuses, tools, err = client.ListTools(ctx, who, agents.MCPSelection{
    Disable: []string{"archive"},
    Tools: map[string]agents.MCPToolSelection{
        "notes": {Include: []string{"search"}, Exclude: []string{"delete"}},
    },
})
```

Agents pass `AgentInput.MCP` automatically. AG-UI accepts the same selection in
`forwardedProps.mcp`. A server with `AlwaysOn` set is mandatory: a run can
neither disable it nor narrow its tools, so its name is ignored in both
`Disable` and `Tools`, the same rule as always-on skills. Narrow one for an
agent with `ServerConfig.ToolFilter` or `client.Only` instead. Every other
server is enabled by default, including newly added ones, unless its name
appears in Disable. Tool selection narrows a server's configured filter; it cannot
restore a tool excluded by `ServerConfig.ToolFilter`. Names are the original
server tool names before prefixes. An empty Include selects all tools and Exclude wins.

An individual connection/authentication failure becomes a connector status so
other connectors remain usable. Store failures return errors. A definition that
is invalid or duplicated, or a server exposing a tool name an earlier server
took, fails only its own connector, reported as a status, so one bad record or
an upstream tool rename never locks the rest out. Connectors keep the store's
order. The HTTP handler still lists unusable records, with an `error`
explaining why. The agent passes statuses into prompt dependencies.
Disabled connectors contribute neither tools nor statuses and do not connect or
resolve credentials. Prompt rendering uses the returned statuses directly; when
all connectors are disabled, there are no statuses and no connector section.

Tool calls read the current configuration. Editing a definition affects
subsequent calls, including calls listed before the edit. The server name comes from `BaseTool.MCPServerName`; the authoritative namespace
comes from `ToolCall.Principal.Namespace`. Tool metadata remains separate from routing. Temporal activities and Restate steps resolve configuration and
credentials at execution time; workflow history contains only descriptors and
statuses, not connection secrets. The client does not retain configuration revisions or cache constructed server
objects. Connection pooling and namespace-scoped schema caching still apply;
existing schemas remain cached until their TTL expires or they are invalidated.

## Connector HTTP API

```go
handler := mcpclient.NewHandler(client, // the agents' whole client
    mcpclient.WithPrincipalResolver(authenticatedPrincipal), // who and which namespace, as agent runs name them
    mcpclient.WithOAuth(oauthProvider), // optional; share with the client
)
mux.Handle("/mcp/", http.StripPrefix("/mcp", handler))
```

| Route | Behavior |
| --- | --- |
| `GET /mcp/` | The requester's connector summaries, without secrets |
| `GET /mcp/{server}/connect` | Start OAuth using the current definition |
| `GET /mcp/{server}/callback` | Validate state/PKCE, exchange code, persist tokens |
| `POST /mcp/{server}/callback` | Finish an attempt the app's own page relays (see [OAUTH.md](OAUTH.md)) |

OAuth routes require `WithOAuth`. All routes require a trusted namespace
resolver; without one, requests are forbidden. A summary's `alwaysOn` says a
run cannot turn the server off. The handler never writes: a summary's
`readOnly` marks a server no namespace owns, and a host that lets users add
servers serves its own write routes. Such a route validates with
`ValidateServerConfig`, and its delete calls the OAuth provider's `Disconnect`
first, to forget the user's grant. Applications own user authentication.

A namespace's own definitions cannot contain `{{` template delimiters, including
in headers or nested metadata. `ValidateServerConfig` rejects them, and client
discovery validates the same rule. Only definitions no namespace owns can
resolve templates: headers and env against the principal, metadata against
the principal plus the call's thread, turn context, forwarded props and app
state.
Literal user-supplied headers and metadata remain supported.

A namespace's endpoints must use public HTTP(S) addresses. Private, loopback, link-local,
multicast, and special-use IPs are rejected, including cloud metadata addresses
and IPv4-mapped IPv6. Literal addresses and local hostnames are checked at
registration. DNS names are checked when connecting: every answer must be public,
and the socket connects directly to a vetted IP, preventing DNS rebinding.
These requests bypass environment proxies. MCP requests, redirects, and SSE
message endpoints must stay on the configured origin.

The same public-address policy applies to a namespace definition's OAuth token URL.
Authorization and callback URLs are only browser redirects, so they need HTTPS
(or loopback HTTP for local development) but not a public address. Code exchanges and
token refreshes use the protected transport and cannot redirect to another
origin. A provider's custom `HTTPClient` applies only to definitions no
namespace owns. Those remain trusted application configuration and can use local
services, templates, and custom OAuth transports. Additional deployment-specific
egress restrictions belong in the application's network policy.

For the SDK web handler, use:

```go
web.Handler(registry,
    agui.WithPrincipalResolver(authenticatedPrincipal),
    agui.WithMCPClient(client, mcpclient.WithOAuth(oauthProvider)),
)
```

These routes are mounted under `/api/agui/mcp`. The listing passes nil run
context to the store; a custom store should return its namespace's catalog in
that case. Register OAuth redirect URLs using the complete callback path.

## Credentials and caching

`ServerConfig.Authorization` holds OAuth application settings. Share one
`OAuthCredentialProvider` between client and handler:

```go
client := mcpclient.NewClient(store, // an InlineStore, FileStore, or your own
    mcpclient.WithCredentials(provider),
    mcpclient.WithSchemaCache(cache),
)
```

For a custom `CredentialProvider`, set `UseCredentials: true` on the configs that
need it; a namespace's own cannot set it. Public definitions do not use the
provider. OAuth tokens are keyed by the execution namespace and
`OAuthCredentialKey`, which binds the definition's owner, name, and OAuth client. OAuth needs no provider-side registration;
HTTP authorization can start before the first agent run. See [OAuth setup](OAUTH.md).
A definition given to `NewInlineStore` can instead carry a
`CredentialsProvider` of its own for that server alone; it is never JSON, and a
namespace's own definitions cannot set one. See [a server's
own credentials provider](OAUTH.md#a-servers-own-credentials-provider).

Set `CacheTTLSeconds` and `DefaultCacheScope` in each config. Explicit server
cache scope takes precedence; absent scopes default to private unless configured
otherwise. Use public scope only when all users see the same tool list.
