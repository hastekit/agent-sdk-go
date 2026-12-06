# MCP configuration stores

All MCP servers are defined by `ServerConfig`. A client reads them from one
store: global servers, the developer's, under `SystemNamespace` (`"system"`),
and each namespace's own under that namespace. Servers written in code are
global too.

```go
store, err := mcpclient.NewFileStore("./data/mcp")
if err != nil {
    return err
}

client := mcpclient.NewClient(store,
    // Developer-owned definitions, kept out of the store.
    mcpclient.WithInlineServers(mcpclient.ServerConfig{
        Name:       "docs",
        Endpoint:   "https://example.com/mcp",
        Transport:  mcpclient.TransportStreamableHTTP,
        ToolPrefix: "docs__",
    }),
)

agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name: "Assistant", LLM: model, MCPClient: client,
})
```

`WithInlineServers(configs...)` validates and copies its definitions: each must
leave `Namespace` empty, and an invalid one fails every listing. They are never
written. The store may be nil, for a client of inline servers alone.

## Store contract and ownership

```go
type Store interface {
    ListServerConfigs(context.Context, string, map[string]any) ([]ServerConfig, error)
}
```

The arguments are context, namespace, and run context. Run context uses the
SDK's existing `map[string]any` type. Return the records of the requested
namespace only. A host can bring its own store, such as one over a database.

- `NewClient(store, ...)` reads the store under `SystemNamespace` for global
  servers and under the run's namespace for the namespace's own, and sets each
  record's `Namespace` from where it came from: empty for a global, the
  namespace for a user's own. A run's namespace is never `system`: the client
  refuses to list for it, and the handler to manage it.
- Global servers, inline or stored, take precedence over user definitions with
  the same name. An invalid or duplicate global fails the listing; invalid or
  duplicate user-owned records fail only their own connector (see below).
- `client.Only(servers)` returns a client with only the named servers, global
  or the namespace's, each narrowed by its `ToolFilter`, so an agent can take
  part of a catalog:

  ```go
  picked := client.Only(map[string]mcpclient.ToolFilter{
      "docs":   {},                                                // all its tools
      "github": {Include: []string{"get_issue", "search_issues"}}, // only these
      "gmail":  {Include: []string{"search"}},                     // each user's own gmail
  })
  ```

  Users' servers the map does not name are dropped, including ones added later.
  A kept global wins over a user's server with the same name, as usual.

  Tool names are original server names, before any prefix. A tool filter narrows
  the server's own `ServerConfig.ToolFilter` and cannot restore a tool it
  excludes; per-run `MCPSelection.Tools` narrows further. The narrowing also
  applies when tools are called, so a server or tool left out is neither listed
  nor callable. Unknown server names are ignored, an empty map leaves no
  servers, and calling `Only` on a narrowed client narrows it further. A global
  left out does not shadow a kept user server with the same name; OAuth grants
  stay bound to the global definition. The narrowed client shares the client's
  connections and caches. Give `NewHandler` the whole client, so users manage
  their servers there and every global name stays reserved.
- `Put(ctx, namespace, config)` and `Delete(ctx, namespace, name)` form the optional
  `MutableStore` interface. Put uses its namespace argument rather
  than trusting `config.Namespace`. `NewHandler` validates every definition
  before it reaches Put, and never writes `SystemNamespace`; write global
  servers through trusted server-side calls such as
  `store.Put(ctx, mcpclient.SystemNamespace, config)`.

`NewFileStore(root)` keeps one JSON `ServerConfig` per file, named by its
server; the path says which server and namespace it is:

```text
<root>/system/docs.json         a global server
<root>/user/alice/notes.json    alice's own
```

```json
{"endpoint":"https://notes.example/mcp","transport":"streamable-http"}
```

Every listing reads the folder again, so a definition saved by any process
sharing the folder appears on the next run. Definitions can hold secrets
(headers, OAuth client secrets), so folders and files are created readable by
their owner alone. A file that is not a valid definition is listed by name, so
the client reports it unusable and its owner can delete or replace it. For
transactional writes across processes, implement a database store.

## Discovery and selection

```go
statuses, tools, err := client.ListTools(ctx, namespace, runContext)

// The optional selection narrows the namespace's own servers for this run.
statuses, tools, err = client.ListTools(ctx, namespace, runContext, agents.MCPSelection{
    Disable: []string{"archive"},
    Tools: map[string]agents.MCPToolSelection{
        "notes": {Include: []string{"search"}, Exclude: []string{"delete"}},
    },
})
```

Agents pass `AgentInput.MCP` automatically. AG-UI accepts the same selection in
`forwardedProps.mcp`. Global servers are mandatory: a run can neither disable
them nor narrow their tools, so their names are ignored in both `Disable` and
`Tools`, the same rule as always-on skills. Narrow a global server for an agent with
`ServerConfig.ToolFilter` or `client.Only` instead. Namespace-owned servers are
enabled by default, including newly added servers, unless their names appear in
Disable. Tool selection narrows a namespace server's configured filter; it cannot
restore a tool excluded by `ServerConfig.ToolFilter`. Names are the original
server tool names before prefixes. An empty Include selects all tools and Exclude wins.

An individual connection/authentication failure becomes a connector status so
other connectors remain usable. Store failures, invalid global definitions, and
tool-name collisions between globals return errors: the developer owns them. A
user-owned definition that is invalid, duplicated, or exposes a tool name already
taken fails only its own connector, reported as a status, so one bad record or an
upstream tool rename never locks its owner out. Globals are listed first so they
always keep their tool names; within each group, connectors are ordered by name.
The HTTP handler still lists unusable user records, with an `error` explaining
why, and lets their owner delete or replace them. The agent passes statuses into prompt dependencies.
Disabled connectors contribute neither tools nor statuses and do not connect or
resolve credentials. Prompt rendering uses the returned statuses directly; when
all connectors are disabled, there are no statuses and no connector section.

Tool calls read the current configuration. Editing a definition affects
subsequent calls, including calls listed before the edit. The server name comes from `BaseTool.MCPServerName`; the authoritative namespace
comes from `ToolCall.Namespace`. Tool metadata remains separate from routing. Temporal activities and Restate steps resolve configuration and
credentials at execution time; workflow history contains only descriptors and
statuses, not connection secrets. The client does not retain configuration revisions or cache constructed server
objects. Connection pooling and namespace-scoped schema caching still apply;
existing schemas remain cached until their TTL expires or they are invalidated.

## Connector HTTP API

```go
handler := mcpclient.NewHandler(client, // the agents' whole client
    mcpclient.WithNamespaceResolver(authenticatedNamespace),
    mcpclient.WithOAuth(oauthProvider), // optional; share with the client
)
mux.Handle("/mcp/", http.StripPrefix("/mcp", handler))
```

| Route | Behavior |
| --- | --- |
| `GET /mcp/` | Visible connector summaries, without secrets |
| `PUT /mcp/{server}` | Create or replace the authenticated user's config |
| `DELETE /mcp/{server}` | Remove the authenticated user's config |
| `GET /mcp/{server}/connect` | Start OAuth using the current definition |
| `GET /mcp/{server}/callback` | Validate state/PKCE, exchange code, persist tokens |
| `POST /mcp/{server}/callback` | Finish an attempt the app's own page relays (see [OAUTH.md](OAUTH.md)) |

OAuth routes require `WithOAuth`. All routes require a trusted namespace resolver;
without one, or for `SystemNamespace`, requests are forbidden. `NewHandler(client, ...)`
shows the client's catalog for the requester. Writes go to the client's store,
in the requester's namespace; global servers are listed, reserve their names, and
serve OAuth connect, but are never written. When the store is not a `MutableStore`,
or the client has none, the user's servers are listed read-only and writes are
rejected. User HTTP writes allow remote MCP transports, not local process
commands or environment variables. Applications own user authentication.

Namespace-owned definitions cannot contain `{{` template delimiters, including
in headers or nested metadata. Registration rejects them before persistence;
file loading and client discovery validate the same rule.
Only developer-owned global definitions can resolve templates against run context.
Literal user-supplied headers and metadata remain supported.

User endpoints must use public HTTP(S) addresses. Private, loopback, link-local,
multicast, and special-use IPs are rejected, including cloud metadata addresses
and IPv4-mapped IPv6. Literal addresses and local hostnames are checked at
registration. DNS names are checked when connecting: every answer must be public,
and the socket connects directly to a vetted IP, preventing DNS rebinding.
These requests bypass environment proxies. MCP requests, redirects, and SSE
message endpoints must stay on the configured origin.

The same public-address policy applies to a user definition's OAuth token URL.
Authorization and callback URLs are only browser redirects, so they need HTTPS
(or loopback HTTP for local development) but not a public address. Code exchanges and
token refreshes use the protected transport and cannot redirect to another
origin. A provider's custom `HTTPClient` applies only to global definitions.
Global definitions remain trusted application configuration and can use local
services, templates, and custom OAuth transports. Additional deployment-specific
egress restrictions belong in the application's network policy.

For the SDK web handler, use:

```go
web.Handler(registry,
    agui.WithNamespaceResolver(authenticatedNamespace),
    agui.WithMCPClient(client, mcpclient.WithOAuth(oauthProvider)),
)
```

These routes are mounted under `/api/agui/mcp`. Management routes pass nil run
context to stores; a custom store should return its namespace's catalog in that
case. Register OAuth redirect URLs using the complete callback path.

## Credentials and caching

`ServerConfig.Authorization` holds OAuth application settings. Share one
`OAuthCredentialProvider` between client and handler:

```go
client := mcpclient.NewClient(store,
    mcpclient.WithCredentials(provider),
    mcpclient.WithSchemaCache(cache),
)
```

For a custom `CredentialProvider`, set `UseCredentials: true` on global configs
that need it; user-owned configs cannot set it. Public definitions do not use the
provider. OAuth tokens are keyed by the execution namespace and
`OAuthCredentialKey`, which binds the definition's owner, name, and OAuth client. OAuth needs no provider-side registration;
HTTP authorization can start before the first agent run. See [OAuth setup](OAUTH.md).
A definition given with `WithInlineServers` can instead carry a
`CredentialsProvider` of its own for that server alone; it is never JSON,
`FileStore` refuses to save one, and user-owned definitions cannot set one. See [a server's
own credentials provider](OAUTH.md#a-servers-own-credentials-provider).

Set `CacheTTLSeconds` and `DefaultCacheScope` in each config. Explicit server
cache scope takes precedence; absent scopes default to private unless configured
otherwise. Use public scope only when all users see the same tool list.
