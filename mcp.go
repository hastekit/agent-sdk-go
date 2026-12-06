package sdk

import "github.com/hastekit/agent-sdk-go/pkg/agents/mcpclient"

// MCPStore lists MCP server definitions by namespace — see mcpclient.Store.
type MCPStore = mcpclient.Store

// NewMCPClient reads global servers from a store under
// mcpclient.SystemNamespace and each namespace's own under that namespace —
// see mcpclient.NewClient.
var NewMCPClient = mcpclient.NewClient

// NewMCPFileStore keeps MCP server definitions in a folder — see
// mcpclient.NewFileStore.
var NewMCPFileStore = mcpclient.NewFileStore

// WithInlineMCPServers adds global MCP servers written in code.
var WithInlineMCPServers = mcpclient.WithInlineServers

// WithMCPCredentials supplies an MCP client's shared credential resolution.
var WithMCPCredentials = mcpclient.WithCredentials

// WithMCPSchemaCache supplies an MCP client's shared discovery caching.
var WithMCPSchemaCache = mcpclient.WithSchemaCache
