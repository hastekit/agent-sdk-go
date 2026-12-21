package routines

import (
	"context"
	"errors"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/local_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/principal"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
)

type runtimeFunc func(context.Context, *agents.Agent, *agents.AgentInput) (*agents.AgentOutput, error)

func (f runtimeFunc) Run(ctx context.Context, a *agents.Agent, in *agents.AgentInput) (*agents.AgentOutput, error) {
	return f(ctx, a, in)
}

type registry struct{ agent *agents.Agent }

func (r registry) Agent(name string) (*agents.Agent, bool) { return r.agent, name == r.agent.Name }
func (r registry) AgentNames() []string                    { return []string{r.agent.Name} }

func static(agent *agents.Agent) agents.Registry { return agents.StaticRegistry(registry{agent}) }
func TestAgentExecutorDispatchesUserMessageAndTrustedContext(t *testing.T) {
	var input *agents.AgentInput
	agent := agents.NewAgent(&agents.AgentOptions{Name: "assistant", StreamBroker: streambroker.NewMemoryStreamBroker(), Runtime: runtimeFunc(func(_ context.Context, _ *agents.Agent, in *agents.AgentInput) (*agents.AgentOutput, error) {
		input = in
		return &agents.AgentOutput{Status: agentstate.RunStatusCompleted}, nil
	})})
	trusted := map[string]any{"credential": "trusted"}
	ex := &AgentExecutor{Registry: static(agent), ForwardedPropsResolver: func(_ context.Context, r Routine) (map[string]any, error) {
		if r.Principal.Namespace != "tenant" {
			t.Fatal("wrong namespace")
		}
		return trusted, nil
	}}
	r := Routine{Definition: definition(), ID: "routine", Principal: principal.Principal{Namespace: "tenant"}}
	run := Run{ID: "occurrence", AgentRunID: "attempt"}
	if err := ex.Execute(context.Background(), r, run); err != nil {
		t.Fatal(err)
	}
	if input.GroupID != "routine" || input.Principal.Namespace != "tenant" || input.RunID != "attempt" || input.ThreadID != "occurrence" || input.ConversationID != "occurrence" {
		t.Fatalf("%+v", input)
	}
	message := input.Message.Messages[0].OfInputMessage
	if message.Role != "user" || message.Content[0].OfInputText.Text != r.Instruction {
		t.Fatalf("%+v", message)
	}
	if input.ForwardedProps["credential"] != "trusted" || len(input.ForwardedProps) != 1 {
		t.Fatal(input.ForwardedProps)
	}
	if len(trusted) != 1 {
		t.Fatal("mutated trusted context")
	}
	if ok, _ := ex.HasAgent(context.Background(), principal.Principal{Namespace: "default"}, "assistant"); !ok {
		t.Fatal("assistant should be available")
	}
	if ok, _ := ex.HasAgent(context.Background(), principal.Principal{Namespace: "default"}, "missing"); ok {
		t.Fatal("agent validation")
	}
	r.Agent = "missing"
	if err := ex.Execute(context.Background(), r, run); err == nil {
		t.Fatal("missing agent accepted")
	}
}
func TestAgentExecutorPropagatesPause(t *testing.T) {
	agent := agents.NewAgent(&agents.AgentOptions{Name: "assistant", StreamBroker: streambroker.NewMemoryStreamBroker(), Runtime: runtimeFunc(func(context.Context, *agents.Agent, *agents.AgentInput) (*agents.AgentOutput, error) {
		return &agents.AgentOutput{Status: agentstate.RunStatusPaused}, nil
	})})
	ex := &AgentExecutor{Registry: static(agent)}
	if err := ex.Execute(context.Background(), Routine{Definition: definition()}, Run{}); !errors.Is(err, ErrPaused) {
		t.Fatal(err)
	}
}

func (runtimeFunc) RegisterAgent(*agents.AgentOptions) error { return nil }
func (runtimeFunc) StreamBroker() agents.StreamBroker        { return nil }

type groupTestLLM struct{}

func (groupTestLLM) NewStreamingResponses(context.Context, *agents.ModelCall, *responses.Request, func(*responses.ResponseChunk)) (*responses.Response, error) {
	return &responses.Response{}, nil
}

func TestRoutineExecutionPersistsGroup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := history.NewFileConversationPersistence(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	// Match stores containing legacy records with an empty run ID.
	if err := store.SaveMessages(ctx, principal.Principal{Namespace: "tenant"}, history.DefaultGroupID, "", false, "", "", "legacy-thread", "legacy-conversation", nil, nil); err != nil {
		t.Fatal(err)
	}
	broker := streambroker.NewMemoryStreamBroker()
	agent := agents.NewAgent(&agents.AgentOptions{Name: "assistant", History: history.NewConversationManager(store, history.WithMessageAttribution()), StreamBroker: broker, Runtime: local_runtime.NewLocalRuntime(broker), Middlewares: []agents.Middleware{agents.NoopMiddleware{}}}).WithLLM(groupTestLLM{})
	executor := &AgentExecutor{Registry: static(agent)}
	_, cursor, err := broker.ReadRunEvents(ctx, []string{"tenant"}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	routine := Routine{Definition: definition(), ID: "routine-1", Principal: principal.Principal{Namespace: "tenant"}}
	if err := executor.Execute(ctx, routine, Run{ID: "occurrence-1", AgentRunID: "attempt-1"}); err != nil {
		t.Fatal(err)
	}
	normal, err := store.ListThreads(ctx, principal.Principal{Namespace: "tenant"}, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(normal) != 1 || normal[0].ThreadID != "legacy-thread" {
		t.Fatalf("routine leaked into normal conversations: %+v", normal)
	}
	grouped, err := store.ListThreads(ctx, principal.Principal{Namespace: "tenant"}, routine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(grouped) != 1 {
		t.Fatalf("missing routine conversation: %+v", grouped)
	}
	// A normal UI follow-up must retain the routine group.
	if _, err := agent.Run(ctx, &agents.AgentInput{Principal: agents.Principal{Namespace: "tenant"}, GroupID: history.DefaultGroupID, ThreadID: "occurrence-1", Message: history.Message{Messages: []responses.InputMessageUnion{responses.UserMessage("Follow up")}}}); err != nil {
		t.Fatal(err)
	}
	// Both the initial routine run and its UI follow-up must notify the sidebar
	// using the persisted group, even when the follow-up input says default.
	events, _, err := broker.ReadRunEvents(ctx, []string{"tenant"}, cursor, 0)
	if err != nil || len(events) != 4 {
		t.Fatalf("expected start/finish events for both runs: %+v, %v", events, err)
	}
	for _, event := range events {
		if event.GroupID != routine.ID || event.ThreadID != "occurrence-1" {
			t.Fatalf("routine notification lost its group: %+v", event)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := history.NewFileConversationPersistence(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	normal, err = reopened.ListThreads(ctx, principal.Principal{Namespace: "tenant"}, history.DefaultGroupID)
	if err != nil || len(normal) != 1 || normal[0].ThreadID != "legacy-thread" {
		t.Fatalf("routine appeared in Recents after restart: %+v, %v", normal, err)
	}
	grouped, err = reopened.ListThreads(ctx, principal.Principal{Namespace: "tenant"}, routine.ID)
	if err != nil || len(grouped) != 1 {
		t.Fatalf("routine history missing after restart: %+v, %v", grouped, err)
	}
}

// A routine's runs act for whoever its executor's resolver names.
func TestAgentExecutorNamesThePrincipal(t *testing.T) {
	var input *agents.AgentInput
	agent := agents.NewAgent(&agents.AgentOptions{Name: "assistant", StreamBroker: streambroker.NewMemoryStreamBroker(), Runtime: runtimeFunc(func(_ context.Context, _ *agents.Agent, in *agents.AgentInput) (*agents.AgentOutput, error) {
		input = in
		return &agents.AgentOutput{Status: agentstate.RunStatusCompleted}, nil
	})})
	ex := &AgentExecutor{Registry: static(agent), PrincipalResolver: func(_ context.Context, r Routine) (agents.Principal, error) {
		return agents.Principal{ID: "routine:" + r.ID, Attributes: map[string]string{"tenant": r.Principal.Namespace}}, nil
	}}
	r := Routine{Definition: definition(), ID: "routine", Principal: principal.Principal{Namespace: "tenant"}}
	if err := ex.Execute(context.Background(), r, Run{ID: "occurrence", AgentRunID: "attempt"}); err != nil {
		t.Fatal(err)
	}
	if input.Principal.Attributes["tenant"] != "tenant" || input.Principal.ID != "routine:routine" {
		t.Fatalf("%+v", input.Principal)
	}
	ex.PrincipalResolver = func(context.Context, Routine) (agents.Principal, error) {
		return agents.Principal{}, errors.New("unknown owner")
	}
	if err := ex.Execute(context.Background(), r, Run{ID: "occurrence-2", AgentRunID: "attempt-2"}); err == nil {
		t.Fatal("a routine with no resolvable principal ran")
	}
}
