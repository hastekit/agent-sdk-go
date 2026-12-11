package agents

import "github.com/hastekit/agent-sdk-go/pkg/principal"

// Principal is who a run acts for. Set it on AgentInput: the run hands it to
// its model calls and tool calls, to the sub-agents and background runs it
// starts, and to the provider call's context (principal.FromContext).
//
// It is separate from RunContext, which is the application's data for prompts
// and templates, and from Namespace, which only partitions storage.
type Principal = principal.Principal
