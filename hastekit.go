package sdk

import (
	"fmt"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"strings"
)

type Agent = agents.Agent
type ModelParameters = responses.Parameters

// AgentMiddleware wraps agent operations. Embed agents.NoopMiddleware and
// override the Wrap methods relevant to your implementation. The root
// Middleware alias remains the gateway/provider middleware API.
type AgentMiddleware = agents.Middleware

// ToolCallMiddleware wraps a tool call — see agents.ToolCallMiddleware.
type ToolCallMiddleware = agents.ToolCallMiddleware

// ModelCallMiddleware wraps a call to the model — see agents.ModelCallMiddleware.
type ModelCallMiddleware = agents.ModelCallMiddleware
type HistoryMiddleware = agents.HistoryMiddleware
type PromptMiddleware = agents.PromptMiddleware

// CodeModeOptions shape code mode — see agents.CodeModeOptions.
type CodeModeOptions = agents.CodeModeOptions

type AgentConfig struct {
	Name          string
	LLM           llm.Provider
	Output        map[string]any
	Tools         []Tool
	Handoffs      []*agents.Handoff
	MCPClient     agents.MCPClient
	MaxLoops      *int
	History       *history.CommonConversationManager
	Instruction   agents.SystemPromptProvider
	Parameters    responses.Parameters
	StickyHandoff bool

	// SkillClient lists the agent's skills and serves enabled ones through
	// read_skill: NewSkillClient over a store such as NewDirSkillStore's.
	SkillClient agents.SkillClient

	// ClientTools configures tools the client runs itself (AG-UI frontend
	// tools): how long a call waits for the client's result before the run
	// pauses on it. The zero value waits agents.DefaultClientToolTimeout.
	ClientTools agents.ClientToolOptions

	// Middlewares wrap model/tool calls, history loads/saves and prompt
	// retrieval. Embed agents.NoopMiddleware and override selected methods.
	Middlewares []agents.Middleware

	// SelfSpawn lets the agent hand tasks to fresh copies of itself, through
	// a tool it adds by itself — see agents.AgentOptions.SelfSpawn.
	SelfSpawn *agents.SelfSpawnOptions

	// CodeMode has the model call tools by writing code that calls them,
	// rather than one at a time — see agents.CodeModeOptions.
	CodeMode *CodeModeOptions
}

func (ac *AgentConfig) toAgentOptions() *agents.AgentOptions {
	return &agents.AgentOptions{
		Name:          ac.Name,
		LLM:           ac.LLM,
		Output:        ac.Output,
		Tools:         ac.Tools,
		Handoffs:      ac.Handoffs,
		MCPClient:     ac.MCPClient,
		MaxLoops:      ac.MaxLoops,
		History:       ac.History,
		Instruction:   ac.Instruction,
		Parameters:    ac.Parameters,
		StickyHandoff: ac.StickyHandoff,
		SkillClient:   ac.SkillClient,
		ClientTools:   ac.ClientTools,
		Middlewares:   ac.Middlewares,
		SelfSpawn:     ac.SelfSpawn,
		CodeMode:      ac.CodeMode,
	}
}

// NewAgent validates configuration, constructs an agent, and registers its
// resolved configuration with the supplied runtime before returning.
// History, runtime and broker resources remain owned by the caller.
func NewAgent(cfg *AgentConfig, opts ...AgentOption) (*Agent, error) {
	agent, options, err := buildAgent(cfg, opts...)
	if err != nil {
		return nil, err
	}
	if options.Runtime != nil {
		if err := options.Runtime.RegisterAgent(options); err != nil {
			return nil, err
		}
	}
	return agent, nil
}

func buildAgent(cfg *AgentConfig, opts ...AgentOption) (*Agent, *agents.AgentOptions, error) {
	if cfg == nil {
		return nil, nil, fmt.Errorf("agent configuration is nil")
	}
	options := cfg.toAgentOptions()
	for _, opt := range opts {
		if opt == nil {
			return nil, nil, fmt.Errorf("nil agent option")
		}
		opt(options)
	}
	return buildAgentFromOptions(options)
}

// buildAgentFromOptions validates resolved options, fills what they leave to
// a default, and constructs the agent.
func buildAgentFromOptions(options *agents.AgentOptions) (*Agent, *agents.AgentOptions, error) {
	if strings.TrimSpace(options.Name) == "" {
		return nil, nil, fmt.Errorf("agent name is required")
	}
	if options.LLM == nil {
		return nil, nil, fmt.Errorf("agent model is required")
	}
	if options.MaxLoops != nil && *options.MaxLoops < 0 {
		return nil, nil, fmt.Errorf("MaxLoops must not be negative")
	}
	if options.StreamBroker == nil {
		if options.Runtime != nil {
			return nil, nil, fmt.Errorf("an explicit stream broker is required when configuring a runtime")
		}
		options.StreamBroker = streambroker.NewMemoryStreamBroker()
	}
	return agents.NewAgent(options), options, nil
}

// RemoteAgent is an agent that runs somewhere else and is reached over the
// A2A protocol: see agents.NewRemoteAgent.
type RemoteAgent = agents.RemoteAgent

// RemoteAgentOptions describe a remote agent: see agents.RemoteAgentOptions.
type RemoteAgentOptions = agents.RemoteAgentOptions

// NewRemoteAgent is agents.NewRemoteAgent.
func NewRemoteAgent(opts RemoteAgentOptions) (*RemoteAgent, error) {
	return agents.NewRemoteAgent(opts)
}

// RemoteAgentProxyConfig is what an agent that stands in for a remote one
// takes from this process. Its zero value is usable.
type RemoteAgentProxyConfig struct {
	// Name is the agent's name here. Empty, it is the remote agent's.
	Name string
	// History keeps the agent's threads, as it does any agent's.
	History *history.CommonConversationManager
	// Middlewares wrap the agent's runs. The model call they see is the one
	// that sends the turn to the remote agent.
	Middlewares []agents.Middleware
}

// NewRemoteAgentProxy builds an agent that stands in for a remote one: an
// agent of this process whose every turn is answered by the remote agent. It
// is registered, served, run as a sub-agent and handed off to as an agent
// built here is, with threads, history and streams of its own:
//
//	support, err := hastekit.NewRemoteAgent(hastekit.RemoteAgentOptions{Name: "support", URL: "https://support.example.com"})
//	agent, err := hastekit.NewRemoteAgentProxy(support, nil)
//	err = registry.Register(agent)
//
// Options apply as they do to NewAgent; the agent's model is the remote agent,
// and it has no tools. See agents.RemoteAgentProxy for how a turn reaches the
// remote agent, and what the remote agent must support. The remote agent
// stays the caller's to Close.
func NewRemoteAgentProxy(remote *RemoteAgent, cfg *RemoteAgentProxyConfig, opts ...AgentOption) (*Agent, error) {
	if remote == nil {
		return nil, fmt.Errorf("remote agent is nil")
	}
	base := &agents.AgentOptions{}
	if cfg != nil {
		base.Name, base.History, base.Middlewares = cfg.Name, cfg.History, cfg.Middlewares
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("nil agent option")
		}
		opt(base)
	}
	agent, options, err := buildAgentFromOptions(agents.RemoteAgentProxy(remote, base))
	if err != nil {
		return nil, err
	}
	if options.Runtime != nil {
		if err := options.Runtime.RegisterAgent(options); err != nil {
			return nil, err
		}
	}
	return agent, nil
}

// MustNewAgent is NewAgent for static configuration where failure is a programmer error.
func MustNewAgent(cfg *AgentConfig, opts ...AgentOption) *Agent {
	agent, err := NewAgent(cfg, opts...)
	if err != nil {
		panic(err)
	}
	return agent
}

type AgentOption func(options *agents.AgentOptions)

// WithRuntime selects a runtime and uses its StreamBroker. A nil runtime uses
// local execution with a default in-memory broker. NewAgent registers the resolved
// configuration with the runtime; start Temporal/Restate workers with Serve.
func WithRuntime(runtime agents.Runtime) AgentOption {
	return func(opts *agents.AgentOptions) {
		opts.Runtime = runtime
		opts.StreamBroker = nil
		if runtime != nil {
			opts.StreamBroker = runtime.StreamBroker()
		}
	}
}
