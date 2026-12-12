package agents

import "github.com/hastekit/agent-sdk-go/pkg/principal"

// Principal is who a run acts for. Set it on AgentInput: the run hands it to
// its model calls and tool calls, to the sub-agents and background runs it
// starts, and to the provider each model call is sent through
// (llm.CallProvider).
//
// It is separate from RunContext, which is the application's data for prompts
// and templates, and from Namespace, which only partitions storage.
type Principal = principal.Principal
