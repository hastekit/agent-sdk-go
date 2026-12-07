package runtime_test

import (
	"context"
	"testing"

	"github.com/hastekit/agent-sdk-go/internal/testutil"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/restate_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/agents/runtime/temporal_runtime"
	"github.com/hastekit/agent-sdk-go/pkg/agents/subagents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/tools"
)

func TestLocalExecutorOverlapsSubAgentRuns(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(map[bool]string{false: "different agents", true: "same agent"}[same], func(t *testing.T) {
			calls, runtime := testutil.ParallelAgentCalls(same)
			results := (&agents.DefaultToolExecutor{}).ExecuteAll(context.Background(), calls)
			for i, result := range results {
				if result.Err != nil {
					t.Fatal(result.Err)
				}
				if result.Response.CallID != calls[i].ToolCall.CallID || result.Response.StateUpdates["sub_agent_thread_id/"+calls[i].ToolName] != "existing-thread" {
					t.Fatal("call identity or existing thread changed")
				}
			}
			if runtime.Arrived.Load() != 2 {
				t.Fatal("missing sub-agent run")
			}
		})
	}
}

func TestLocalExecutorOverlapsCatalogSubAgentRuns(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(map[bool]string{false: "different agents", true: "same agent"}[same], func(t *testing.T) {
			calls, runtime := testutil.ParallelCatalogCalls(same)
			results := (&agents.DefaultToolExecutor{}).ExecuteAll(context.Background(), calls)
			for i, result := range results {
				if result.Err != nil {
					t.Fatal(result.Err)
				}
				if result.Response.CallID != calls[i].ToolCall.CallID {
					t.Fatal("call identity changed")
				}
			}
			if runtime.Arrived.Load() != 2 {
				t.Fatal("missing sub-agent run")
			}
		})
	}
}

// Sub-agent calls opt into parallel execution without claiming to be read-only.
// Durable wrappers must preserve the opt-in, including repeated calls to one tool.
func TestSubAgentCallsAreScheduledConcurrently(t *testing.T) {
	first := agents.NewAgent(&agents.AgentOptions{Name: "first"})
	second := agents.NewAgent(&agents.AgentOptions{Name: "second"})
	parent := &agents.AgentOptions{Name: "parent", SubAgents: subagents.NewClient(nil, subagents.WithSelf())}
	agents.NewAgent(parent)
	cases := map[string][]agents.Tool{
		"sync": {
			tools.NewAgentTool("first", "", first, tools.SubAgentContextModeNone),
			tools.NewAgentTool("second", "", second, tools.SubAgentContextModeNone),
		},
		"async start": {
			tools.NewAsyncAgentTool("first", "", first, tools.SubAgentContextModeNone),
			tools.NewAsyncAgentTool("second", "", second, tools.SubAgentContextModeNone),
		},
		"call_sub_agent": {parent.Tools[0], parent.Tools[0]},
	}
	for _, name := range []string{"sync", "async start", "call_sub_agent"} {
		pair := cases[name]
		cases[name+" same agent"] = []agents.Tool{pair[0], pair[0]}
	}
	for name, pair := range cases {
		for runtime, wrap := range map[string]func(agents.Tool) agents.Tool{
			"local": func(tool agents.Tool) agents.Tool { return tool },
			"temporal": func(tool agents.Tool) agents.Tool {
				return temporal_runtime.NewTemporalToolProxy(nil, "parent", tool)
			},
			"restate": func(tool agents.Tool) agents.Tool {
				return restate_runtime.NewRestateTool(nil, tool, nil)
			},
		} {
			t.Run(name+"/"+runtime, func(t *testing.T) {
				calls := make([]agents.ExecutableToolCall, len(pair))
				for i, tool := range pair {
					calls[i] = agents.ExecutableToolCall{Index: i, Tool: wrap(tool)}
				}
				started, completed := 0, 0
				results := agents.ExecuteToolBatches(calls, func(call agents.ExecutableToolCall) func() agents.ToolExecutionResult {
					started++
					if call.Tool.GetToolDescriptor().Annotations.IsReadOnly() {
						t.Fatal("sub-agent tool incorrectly advertised as read-only")
					}
					return func() agents.ToolExecutionResult {
						if started != len(pair) {
							t.Fatal("waited before all sub-agent calls started")
						}
						completed++
						return agents.ToolExecutionResult{Response: &agents.ToolCallResponse{}}
					}
				})
				if completed != len(pair) || len(results) != len(pair) {
					t.Fatal("sub-agent call was not awaited")
				}
			})
		}
	}
}
