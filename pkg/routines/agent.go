package routines

import (
	"context"
	"errors"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"
)

var ErrPaused = errors.New("agent paused awaiting input; resume through the application's agent API")

// AgentLister is an Executor that can list the agents a namespace's routines
// may target, for the routes and tools that offer them.
type AgentLister interface {
	AgentNames(ctx context.Context, who principal.Principal) ([]string, error)
}

// AgentExecutor dispatches to registered agents using their configured runtime.
// Each occurrence gets an isolated thread. ForwardedPropsResolver optionally
// loads trusted per-occurrence data at execution time, never from tool
// arguments, as the run's ForwardedProps.
// Agents are looked up in the routine's own namespace, so a routine can target
// its namespace's own agents (agentconfig.Registry) as well as shared ones;
// wrap agents built in code with agents.StaticRegistry.
type AgentExecutor struct {
	Registry               agents.Registry
	ForwardedPropsResolver func(context.Context, Routine) (map[string]any, error)
	// PrincipalResolver names who a routine's runs act for, given the routine
	// and the principal who defined it (Routine.Principal). Use it to check that
	// they still exist and may still act, or to refresh their facts; an error
	// fails the occurrence. Nil runs it for Routine.Principal as recorded.
	PrincipalResolver func(context.Context, Routine) (agents.Principal, error)
}

var (
	_ AgentLister = (*AgentExecutor)(nil)
	_ RunStopper  = (*AgentExecutor)(nil)
)

// StopRun stops the occurrence's agent run through its thread's stream.
func (e *AgentExecutor) StopRun(ctx context.Context, r Routine, run Run) error {
	if e == nil || e.Registry == nil {
		return errors.New("no agent registry")
	}
	agent, ok, err := e.Registry.Agent(ctx, r.Principal, r.Agent)
	if err != nil {
		return fmt.Errorf("load agent %q: %w", r.Agent, err)
	}
	if !ok {
		return fmt.Errorf("agent %q no longer available", r.Agent)
	}
	return agent.Stop(ctx, agents.StreamIDForThread(r.Principal.Namespace, run.ID))
}

func (e *AgentExecutor) HasAgent(ctx context.Context, who principal.Principal, name string) (bool, error) {
	if e == nil || e.Registry == nil {
		return false, nil
	}
	_, ok, err := e.Registry.Agent(ctx, who, name)
	return ok, err
}
func (e *AgentExecutor) AgentNames(ctx context.Context, who principal.Principal) ([]string, error) {
	if e == nil || e.Registry == nil {
		return nil, nil
	}
	return e.Registry.AgentNames(ctx, who)
}
func (e *AgentExecutor) Execute(ctx context.Context, r Routine, run Run) error {
	if e == nil || e.Registry == nil {
		return errors.New("no agent registry")
	}
	agent, ok, err := e.Registry.Agent(ctx, r.Principal, r.Agent)
	if err != nil {
		return fmt.Errorf("load agent %q: %w", r.Agent, err)
	}
	if !ok {
		return fmt.Errorf("agent %q no longer available", r.Agent)
	}
	var props map[string]any
	if e.ForwardedPropsResolver != nil {
		var err error
		if props, err = e.ForwardedPropsResolver(ctx, r); err != nil {
			return err
		}
	}
	who := r.Principal.Clone()
	if e.PrincipalResolver != nil {
		var err error
		who, err = e.PrincipalResolver(ctx, r)
		if err != nil {
			return err
		}
	}
	// The run is the routine's namespace's, whoever it acts for.
	switch {
	case who.Namespace == "":
		who.Namespace = r.Principal.Namespace
	case who.Namespace != r.Principal.Namespace:
		return fmt.Errorf("routine %q in namespace %q cannot act for a principal in namespace %q", r.ID, r.Principal.Namespace, who.Namespace)
	}
	// The thread's own stream, so StopRun can reach the occurrence.
	stream := agents.StreamIDForThread(r.Principal.Namespace, run.ID)
	result, err := agent.Run(ctx, &agents.AgentInput{
		GroupID: r.ID, ThreadID: run.ID, ConversationID: run.ID, RunID: run.AgentRunID,
		Message:        history.Message{ID: run.ID, SenderID: "routine:" + r.ID, Messages: []responses.InputMessageUnion{responses.UserMessage(r.Instruction)}},
		ForwardedProps: props,
		Principal:      who,
		StreamID:       stream,
	})
	if ctx.Err() == nil {
		if stopped, _ := agent.StreamBroker().IsStopped(ctx, stream); stopped {
			return ErrStopped
		}
	}
	if err != nil {
		return err
	}
	if result == nil {
		return errors.New("agent returned no result")
	}
	if result.Status == agentstate.RunStatusPaused {
		return ErrPaused
	}
	if result.Status != agentstate.RunStatusCompleted {
		return fmt.Errorf("agent finished with status %s", result.Status)
	}
	return nil
}
