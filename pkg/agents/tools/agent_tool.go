package tools

import "github.com/hastekit/agent-sdk-go/pkg/agents"

// The sub-agent tool lives in package agents, so an agent can give itself one
// (see agents.AgentOptions.SelfSpawn). These names keep code that builds it
// from this package compiling.

type (
	SubAgentContextMode = agents.SubAgentContextMode
	AgentTool           = agents.AgentTool
	AsyncAgentTool      = agents.AsyncAgentTool
	AgentToolOption     = agents.AgentToolOption
)

const (
	SubAgentContextModeNone     = agents.SubAgentContextModeNone
	SubAgentContextModeIsolated = agents.SubAgentContextModeIsolated
)

// NewAgentTool is agents.NewAgentTool.
func NewAgentTool(name string, description string, agent *agents.Agent, contextMode SubAgentContextMode, opts ...AgentToolOption) *AgentTool {
	return agents.NewAgentTool(name, description, agent, contextMode, opts...)
}

// NewAsyncAgentTool is agents.NewAsyncAgentTool.
func NewAsyncAgentTool(name string, description string, agent *agents.Agent, contextMode SubAgentContextMode, opts ...AgentToolOption) *AsyncAgentTool {
	return agents.NewAsyncAgentTool(name, description, agent, contextMode, opts...)
}

// WithoutTracing is agents.WithoutTracing.
func WithoutTracing(t *AgentTool) { agents.WithoutTracing(t) }

// TopLevelOnly is agents.TopLevelOnly.
func TopLevelOnly(t *AgentTool) { agents.TopLevelOnly(t) }

// A remote agent, reached over A2A, is given to an agent as a tool the same
// way. See agents.NewRemoteAgent and agents.NewRemoteAgentTool.

type (
	RemoteAgent           = agents.RemoteAgent
	RemoteAgentOptions    = agents.RemoteAgentOptions
	RemoteAgentTool       = agents.RemoteAgentTool
	AsyncRemoteAgentTool  = agents.AsyncRemoteAgentTool
	RemoteAgentToolOption = agents.RemoteAgentToolOption
)

// NewRemoteAgent is agents.NewRemoteAgent.
func NewRemoteAgent(opts RemoteAgentOptions) (*RemoteAgent, error) {
	return agents.NewRemoteAgent(opts)
}

// NewRemoteAgentTool is agents.NewRemoteAgentTool.
func NewRemoteAgentTool(name string, description string, remote *RemoteAgent, contextMode SubAgentContextMode, opts ...RemoteAgentToolOption) *RemoteAgentTool {
	return agents.NewRemoteAgentTool(name, description, remote, contextMode, opts...)
}

// NewAsyncRemoteAgentTool is agents.NewAsyncRemoteAgentTool.
func NewAsyncRemoteAgentTool(name string, description string, remote *RemoteAgent, contextMode SubAgentContextMode, opts ...RemoteAgentToolOption) *AsyncRemoteAgentTool {
	return agents.NewAsyncRemoteAgentTool(name, description, remote, contextMode, opts...)
}
