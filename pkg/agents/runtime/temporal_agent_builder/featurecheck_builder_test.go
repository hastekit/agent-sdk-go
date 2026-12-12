//go:build featurecheck

package temporal_agent_builder_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentconfig"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/temporal_agent_builder"
	"github.com/hastekit/agent-sdk-go/pkg/agents/streambroker"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
)

// fcbProvider is the scripted provider, recording whom each call was bound to.
type fcbProvider struct {
	*testutil.ScriptedProvider
	mu  sync.Mutex
	who []agents.Principal
}

func (p *fcbProvider) For(call llm.Call) llm.Provider {
	return &fcbBound{fcbProvider: p, bound: call.Principal}
}

type fcbBound struct {
	*fcbProvider
	bound agents.Principal
}

func (b *fcbBound) NewStreamingResponses(ctx context.Context, in *responses.Request) (chan *responses.ResponseChunk, error) {
	b.mu.Lock()
	b.who = append(b.who, b.bound)
	b.mu.Unlock()
	return b.ScriptedProvider.NewStreamingResponses(ctx, in)
}

type fcbProbe struct {
	*agents.BaseTool
	mu    sync.Mutex
	calls []*agents.ToolCall
}

func (p *fcbProbe) Execute(_ context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()
	return &agents.ToolCallResponse{FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
		ID: call.ID, CallID: call.CallID, Output: responses.FunctionCallOutputContentUnion{OfString: utils.Ptr("probe ok")}}}, nil
}

// The no-code (AgentBuilder) Temporal workflow hands a sync sub-agent the
// principal, forwarded props and turn context, and binds every model call,
// the sub-agent's included, to the principal. An async sub-agent's task ref
// carries them for the wake.
func TestFeatureCheck_BuilderSubAgentsCarryPrincipalPropsContext(t *testing.T) {
	who := agents.Principal{ID: "ada@acme.io", Namespace: testutil.FixtureNamespace, Attributes: map[string]string{"plan": "pro"}}
	ctxItems := []agents.ContextItem{{Description: "page", Value: "/docs"}}
	for _, async := range []bool{false, true} {
		name := "sync"
		if async {
			name = "async"
		}
		t.Run(name, func(t *testing.T) {
			broker := streambroker.NewMemoryStreamBroker()
			steps := []testutil.Step{{Tool: "researcher", Arguments: `{"message":"look"}`}, {Tool: "probe"}, {Text: "found"}, {Text: "done"}}
			if async {
				steps = []testutil.Step{{Tool: "researcher", Arguments: `{"message":"look"}`}, {Text: "started"}}
			}
			provider := &fcbProvider{ScriptedProvider: testutil.NewScriptedProvider(steps...)}
			probe := &fcbProbe{BaseTool: &agents.BaseTool{ToolUnion: responses.ToolUnion{OfFunction: &responses.FunctionTool{
				Name: "probe", Description: utils.Ptr("probe"), Parameters: map[string]any{"type": "object", "properties": map[string]any{}}}}}}
			builder, err := agentconfig.NewBuilder(agentconfig.Dependencies{
				Models:       agentconfig.Models{testutil.FixtureModel: provider},
				Tools:        map[string]agents.Tool{"probe": probe},
				History:      history.NewConversationManager(history.NewInMemoryConversationPersistence()),
				StreamBroker: broker,
			})
			require.NoError(t, err)
			store := agentconfig.NewMemoryStore()
			registry, err := agentconfig.NewRegistry(builder, nil, store)
			require.NoError(t, err)
			for _, cfg := range []agentconfig.Config{
				{Name: "researcher", Model: testutil.FixtureModel, Tools: []string{"probe"}},
				{Name: "orchestrator", Model: testutil.FixtureModel, SubAgents: []agentconfig.SubAgent{{Name: "researcher", Async: async}}},
			} {
				_, err := store.Put(context.Background(), testutil.FixtureNamespace, cfg)
				require.NoError(t, err)
			}
			snapshot, err := registry.Snapshot(context.Background(), testutil.FixtureNamespace, "orchestrator")
			require.NoError(t, err)

			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			temporal_agent_builder.New(builder, broker).Register(env)
			var started *temporal_agent_builder.BackgroundTaskInput
			if async {
				env.OnWorkflow("AgentBuilder_BackgroundTaskWorkflow", mock.Anything, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
					started, _ = args.Get(1).(*temporal_agent_builder.BackgroundTaskInput)
				})
			}
			in := builderInput(testutil.FixtureNamespace)
			in.Principal = who
			in.ForwardedProps = map[string]any{"fp": "x"}
			in.Context = ctxItems
			env.ExecuteWorkflow(temporal_agent_builder.WorkflowName, snapshot, in)
			require.True(t, env.IsWorkflowCompleted())
			require.NoError(t, env.GetWorkflowError())
			var out agents.AgentOutput
			require.NoError(t, env.GetWorkflowResult(&out))
			require.Equal(t, agentstate.RunStatusCompleted, out.Status)

			provider.mu.Lock()
			for _, w := range provider.who {
				assert.Equal(t, who, w, "every model call is bound to the principal")
			}
			assert.Len(t, provider.who, len(steps))
			provider.mu.Unlock()

			if async {
				require.NotNil(t, started)
				assert.Equal(t, who, started.Ref.Principal)
				assert.Equal(t, "x", started.Ref.ForwardedProps["fp"])
				assert.Equal(t, ctxItems, started.Ref.Context)
				return
			}
			require.Len(t, probe.calls, 1)
			call := probe.calls[0]
			assert.Equal(t, who, call.Principal)
			assert.Equal(t, testutil.FixtureNamespace, call.Namespace)
			assert.Equal(t, "x", call.ForwardedProps["fp"])
			assert.Equal(t, ctxItems, call.Context)
			assert.Contains(t, strings.Join(provider.Seen()[1].Texts, "\n"), "<context>")
		})
	}
}
