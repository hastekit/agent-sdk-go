package agents_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/agentstate"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/stretchr/testify/require"
)

func deferredTool(name, description string) agents.Tool {
	// fakeTool (from agent_test.go) supplies the Execute method BaseTool
	// lacks; ToolSearch only ever reads the tool's descriptor, never calls
	// Execute, so the tool body is irrelevant here.
	return &fakeTool{
		BaseTool: &agents.BaseTool{
			ToolUnion: responses.ToolUnion{
				OfFunction: &responses.FunctionTool{
					Name:        name,
					Description: utils.Ptr(description),
					Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
				},
			},
			Deferred: true,
		},
	}
}

func runToolSearch(t *testing.T, tools []agents.Tool, args string) *agents.ToolCallResponse {
	t.Helper()
	return runToolSearchWithState(t, tools, args, nil)
}

// runToolSearchWithState runs ToolSearch with state as the run's state
// snapshot, the way the loop hands it what earlier calls wrote.
func runToolSearchWithState(t *testing.T, tools []agents.Tool, args string, state map[string]string) *agents.ToolCallResponse {
	t.Helper()
	search := agents.NewToolSearchTool(tools)
	resp, err := search.Execute(context.Background(), &agents.ToolCall{
		FunctionCallMessage: &responses.FunctionCallMessage{
			ID:        "fc_1",
			CallID:    "call_1",
			Name:      "ToolSearch",
			Arguments: args,
		},
		State: state,
	})
	if err != nil {
		t.Fatalf("ToolSearch execute failed: %v", err)
	}
	return resp
}

// A plain keyword query — the form the tool's schema invites and the one
// the specialist emitted during handoff — must activate the matching
// deferred tool rather than silently no-op.
func TestToolSearch_KeywordQueryActivatesTool(t *testing.T) {
	tools := []agents.Tool{
		deferredTool("get_user_name_by_id", "Look up a user's name from their id"),
		deferredTool("send_email", "Send an email to a recipient"),
	}

	resp := runToolSearch(t, tools, `{"query":"get_user_name_by_id","max_results":1}`)

	if got := resp.ActivatedDeferredTools; !slices.Equal(got, []string{"get_user_name_by_id"}) {
		t.Fatalf("activated = %v, want get_user_name_by_id", got)
	}
	if out := *resp.FunctionCallOutputMessage.Output.OfString; !strings.Contains(out, "get_user_name_by_id") {
		t.Fatalf("output missing activated tool: %q", out)
	}
}

// Keyword matching also works against a word from the description, and
// respects max_results ranking by relevance.
func TestToolSearch_KeywordMatchesDescriptionAndRanks(t *testing.T) {
	tools := []agents.Tool{
		deferredTool("send_email", "Send an email to a user"),
		deferredTool("get_user_name_by_id", "Look up a user's name"),
		deferredTool("delete_account", "Remove an account"),
	}

	// "user" appears in the first two tools' text; max_results caps to 2.
	resp := runToolSearch(t, tools, `{"query":"user","max_results":2}`)

	activated := resp.ActivatedDeferredTools
	if len(activated) != 2 {
		t.Fatalf("activated %d tools, want 2: %v", len(activated), activated)
	}
	for _, name := range activated {
		if name == "delete_account" {
			t.Fatalf("delete_account should not match query 'user': %v", activated)
		}
	}
}

func TestToolSearch_SelectQueryStillWorks(t *testing.T) {
	tools := []agents.Tool{
		deferredTool("get_user_name_by_id", "Look up a user's name"),
		deferredTool("send_email", "Send an email"),
	}

	resp := runToolSearch(t, tools, `{"query":"select:get_user_name_by_id"}`)

	if got := resp.ActivatedDeferredTools; !slices.Equal(got, []string{"get_user_name_by_id"}) {
		t.Fatalf("activated = %v, want get_user_name_by_id", got)
	}
}

func TestToolSearch_NoMatchActivatesNothing(t *testing.T) {
	tools := []agents.Tool{deferredTool("send_email", "Send an email")}

	resp := runToolSearch(t, tools, `{"query":"weather forecast"}`)

	if got := resp.ActivatedDeferredTools; len(got) != 0 {
		t.Fatalf("activated = %v, want none", got)
	}
	if out := *resp.FunctionCallOutputMessage.Output.OfString; !strings.Contains(out, "No matching") {
		t.Fatalf("output should report no match, got: %q", out)
	}
}

// A search reports only what it activated; the loop keeps the running total
// in RunState (see TestAgentLoop_ToolSearchActivationsAccumulateAcrossSearches).
func TestToolSearch_ReportsOnlyThisCallsActivations(t *testing.T) {
	tools := []agents.Tool{
		deferredTool("get_user_name_by_id", "Look up a user's name"),
		deferredTool("send_email", "Send an email"),
	}
	resp := runToolSearch(t, tools, `{"query":"email"}`)
	if !slices.Equal(resp.ActivatedDeferredTools, []string{"send_email"}) {
		t.Fatalf("activated = %v, want send_email", resp.ActivatedDeferredTools)
	}
	if out := *resp.FunctionCallOutputMessage.Output.OfString; out != "Activated tools: send_email" {
		t.Fatalf("output = %q, want only this call's tools", out)
	}
}

// Through the agent loop: after a select: search and then a keyword search,
// the next model request carries both deferred tools.
func TestAgentLoop_ToolSearchActivationsAccumulateAcrossSearches(t *testing.T) {
	llm := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_search_1", "ToolSearch", `{"query":"select:get_user_name_by_id"}`),
		toolCallResponse("call_search_2", "ToolSearch", `{"query":"email"}`),
		textResponse("done"),
	}}
	tools := []agents.Tool{
		deferredTool("get_user_name_by_id", "Look up a user's name"),
		deferredTool("send_email", "Send an email"),
	}
	agent := newScriptedAgent("main", llm, nil, nil, tools, nil)

	out := runAgent(t, agent, &agents.AgentInput{
		Namespace: "test",
		ThreadID:  "thread-tool-search",
		Message:   userMessage("look up the user, then email them"),
	})
	requireStatus(t, out, agentstate.RunStatusCompleted)

	if llm.callCount() != 3 {
		t.Fatalf("model called %d times, want 3", llm.callCount())
	}
	wantByCall := [][]string{
		nil,
		{"get_user_name_by_id"},
		{"get_user_name_by_id", "send_email"},
	}
	for i, want := range wantByCall {
		got := deferredToolNames(llm.request(i).Tools)
		if !slices.Equal(got, want) {
			t.Fatalf("request %d deferred tools = %v, want %v", i, got, want)
		}
	}
}

// deferredToolNames is the names of the request's tools that come from the
// deferred set used in these tests, in request order.
func deferredToolNames(tools []responses.ToolUnion) []string {
	var names []string
	for _, tool := range tools {
		if tool.OfFunction == nil {
			continue
		}
		switch tool.OfFunction.Name {
		case "get_user_name_by_id", "send_email":
			names = append(names, tool.OfFunction.Name)
		}
	}
	return names
}

func deferredToolWithParams(name, description string, properties map[string]any) agents.Tool {
	tool := deferredTool(name, description)
	tool.GetToolDescriptor().ToolUnion.OfFunction.Parameters = map[string]any{"type": "object", "properties": properties}
	return tool
}

func activated(resp *agents.ToolCallResponse) []string {
	return resp.ActivatedDeferredTools
}

// A catalogue of the kind an agent with a few connectors ends up deferring.
func bm25Catalogue() []agents.Tool {
	return []agents.Tool{
		deferredTool("send_email", "Send an email message to one or more recipients"),
		deferredTool("slack_post_message", "Post a message to a Slack channel"),
		deferredTool("list_calendar_events", "List events on the user's calendar between two dates"),
		deferredTool("create_calendar_event", "Create an event on the user's calendar"),
		deferredToolWithParams("get_weather", "Current conditions for a location", map[string]any{
			"city":     map[string]any{"type": "string", "description": "City name"},
			"timezone": map[string]any{"type": "string", "description": "IANA timezone for the returned times"},
		}),
		deferredTool("search_jira_issues", "Search Jira issues with JQL"),
		deferredTool("createJiraIssue", "Open a new ticket in a Jira project"),
		deferredTool("delete_user", "Delete a user account"),
	}
}

func TestToolSearch_BM25RanksTheMostSpecificTool(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"post a message to a slack channel", "slack_post_message"},
		{"show calendar events between two dates", "list_calendar_events"},
		{"schedule a calendar event", "create_calendar_event"},
		{"open a jira ticket", "createJiraIssue"},
		{"find jira issues", "search_jira_issues"},
		{"email someone", "send_email"},
	} {
		got := activated(runToolSearch(t, bm25Catalogue(), `{"query":"`+tc.query+`","max_results":1}`))
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("query %q activated %v, want %s first", tc.query, got, tc.want)
		}
	}
}

// Parameters are searched too: nothing but its "timezone" parameter ties
// get_weather to this query.
func TestToolSearch_MatchesParameters(t *testing.T) {
	got := activated(runToolSearch(t, bm25Catalogue(), `{"query":"timezone"}`))
	if !slices.Equal(got, []string{"get_weather"}) {
		t.Fatalf("activated %v, want [get_weather]", got)
	}
}

// A query that is exactly a tool's name always gets that tool, first.
func TestToolSearch_ExactNameComesFirst(t *testing.T) {
	got := activated(runToolSearch(t, bm25Catalogue(), `{"query":"create_calendar_event","max_results":2}`))
	if len(got) == 0 || got[0] != "create_calendar_event" {
		t.Fatalf("activated %v, want create_calendar_event first", got)
	}
}

// A word fragment BM25 cannot match whole still finds the tool.
func TestToolSearch_FragmentFallsBackToSubstring(t *testing.T) {
	got := activated(runToolSearch(t, bm25Catalogue(), `{"query":"calend","max_results":5}`))
	if !slices.Contains(got, "list_calendar_events") || !slices.Contains(got, "create_calendar_event") {
		t.Fatalf("activated %v, want both calendar tools", got)
	}
}

func TestToolSearch_SelectToleratesSpaces(t *testing.T) {
	got := activated(runToolSearch(t, bm25Catalogue(), `{"query":"select:send_email, delete_user"}`))
	if !slices.Equal(got, []string{"send_email", "delete_user"}) {
		t.Fatalf("activated %v, want [send_email delete_user]", got)
	}
}

// search:<query> and bare keywords are the same search.
func TestToolSearch_SearchPrefixMatchesBareKeywords(t *testing.T) {
	for _, q := range []string{"search:post a message to a slack channel", " search: post a message to a slack channel", "post a message to a slack channel"} {
		got := activated(runToolSearch(t, bm25Catalogue(), `{"query":"`+q+`","max_results":1}`))
		if !slices.Equal(got, []string{"slack_post_message"}) {
			t.Errorf("query %q activated %v, want [slack_post_message]", q, got)
		}
	}
}

// select: activates only real names, in the order asked, and says which
// names it did not know rather than dropping them silently.
func TestToolSearch_SelectReportsUnknownNames(t *testing.T) {
	resp := runToolSearch(t, bm25Catalogue(), `{"query":"select:delete_user,slack,send_email,delete_user"}`)
	if got := activated(resp); !slices.Equal(got, []string{"delete_user", "send_email"}) {
		t.Fatalf("activated %v, want [delete_user send_email]", got)
	}
	out := *resp.FunctionCallOutputMessage.Output.OfString
	if !strings.Contains(out, "No deferred tool is named: slack") || !strings.Contains(out, "search:") {
		t.Fatalf("output should name the unknown tool and point at search:, got %q", out)
	}
}

// The schema the model sees documents both modes.
func TestToolSearch_SchemaDocumentsBothModes(t *testing.T) {
	fn := agents.NewToolSearchTool(nil).GetToolDescriptor().ToolUnion.OfFunction
	query := fn.Parameters["properties"].(map[string]any)["query"].(map[string]string)["description"]
	for _, s := range []string{*fn.Description, query} {
		if !strings.Contains(s, "select:<name>") || !strings.Contains(s, "search:<keywords>") {
			t.Fatalf("description does not document both modes: %q", s)
		}
	}
}

// Activations last for the thread: the next turn's first request still offers
// them, a tool sees them in its RunState, and a thread saved with the old
// state key has them moved into RunState.
func TestDeferredActivationsLastForTheThread(t *testing.T) {
	var seen []string
	probe := newFakeTool("probe", false, "ok")
	inner := probe.execute
	probe.execute = func(ctx context.Context, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
		seen = slices.Clone(call.RunState.ActivatedDeferredTools)
		return inner(ctx, call)
	}
	llm := &scriptedLLM{script: []*responses.Response{
		toolCallResponse("call_search", "ToolSearch", `{"query":"select:send_email"}`),
		toolCallResponse("call_probe", "probe", `{}`),
		textResponse("done"),
		textResponse("again"),
	}}
	tools := []agents.Tool{deferredTool("get_user_name_by_id", "Look up a user's name"), deferredTool("send_email", "Send an email"), probe}
	agent := newScriptedAgent("main", llm, nil, nil, tools, nil)

	requireStatus(t, runAgent(t, agent, &agents.AgentInput{Namespace: "test", ThreadID: "thread-activation", Message: userMessage("email them")}), agentstate.RunStatusCompleted)
	require.Equal(t, []string{"send_email"}, seen)

	requireStatus(t, runAgent(t, agent, &agents.AgentInput{Namespace: "test", ThreadID: "thread-activation", Message: userMessage("and again")}), agentstate.RunStatusCompleted)
	require.Equal(t, []string{"send_email"}, deferredToolNames(llm.request(3).Tools), "the next turn still offers it")
}

// A thread saved when activations lived in the run's state keeps them: the
// next run moves them into RunState and offers the tools.
func TestDeferredActivationsMoveFromTheOldStateKey(t *testing.T) {
	store := history.NewInMemoryConversationPersistence()
	require.NoError(t, store.SaveMessages(t.Context(), "test", "", "", false, "run-0", "", "thread-legacy", "c1",
		[]history.Message{userMessage("earlier")},
		map[string]any{"state": map[string]any{"activated_deferred_tools": "send_email"}, "run_state": map[string]any{"current_step": "complete"}}))
	llm := &scriptedLLM{script: []*responses.Response{textResponse("done")}}
	tools := []agents.Tool{deferredTool("get_user_name_by_id", "Look up a user's name"), deferredTool("send_email", "Send an email")}
	agent := newScriptedAgent("main", llm, history.NewConversationManager(store), nil, tools, nil)

	requireStatus(t, runAgent(t, agent, &agents.AgentInput{Namespace: "test", ThreadID: "thread-legacy", Message: userMessage("now")}), agentstate.RunStatusCompleted)
	require.Equal(t, []string{"send_email"}, deferredToolNames(llm.request(0).Tools))
}
