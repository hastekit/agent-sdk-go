package agents

import "context"

type Runtime interface {
	// RegisterAgent registers the resolved configuration before execution. NewAgent
	// calls it after validation. Runtimes that need no registration may return nil.
	RegisterAgent(options *AgentOptions) error
	// StreamBroker returns the broker shared by the runtime and its agents.
	StreamBroker() StreamBroker
	Run(ctx context.Context, agent *Agent, in *AgentInput) (*AgentOutput, error)
}

// InProcessRuntime is implemented by a runtime that runs the whole agent in
// this process, so a background task's wait can be held in memory as it is
// without a runtime. A runtime that doesn't implement it is treated as durable.
type InProcessRuntime interface {
	RunsInProcess() bool
}

func runsInProcess(r Runtime) bool {
	ip, ok := r.(InProcessRuntime)
	return ok && ip.RunsInProcess()
}
