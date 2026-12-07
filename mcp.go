package sdk

import "github.com/hastekit/agent-sdk-go/pkg/agents/mcpclient"

// MCPStore lists the MCP servers a namespace may use — see mcpclient.Store.
type MCPStore = mcpclient.Store

// NewMCPClient reads MCP servers from a store — see mcpclient.NewClient.
var NewMCPClient = mcpclient.NewClient

// NewMCPInlineStore serves MCP servers written in code — see
// mcpclient.NewInlineStore.
var NewMCPInlineStore = mcpclient.NewInlineStore

// NewMCPFileStore reads MCP servers from one JSON file — see
// mcpclient.NewFileStore.
var NewMCPFileStore = mcpclient.NewFileStore

// WithMCPCredentials supplies an MCP client's shared credential resolution.
var WithMCPCredentials = mcpclient.WithCredentials

// WithMCPSchemaCache supplies an MCP client's shared discovery caching.
var WithMCPSchemaCache = mcpclient.WithSchemaCache
