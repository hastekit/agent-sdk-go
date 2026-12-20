package mcpclient

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// filterFixture stores three globals, under "", and two of
// alice's own servers. One of alice's shares its name with a global.
func filterFixture(t *testing.T) *memoryStore {
	t.Helper()
	ctx := t.Context()
	store := newTestStore(t)
	require.NoError(t, store.Put(ctx, "", catalogConfig("docs", catalogServer(t, "global docs"))))
	require.NoError(t, store.Put(ctx, "", catalogConfig("search", catalogServer(t, "global search"))))
	ops := catalogConfig("ops", catalogServer(t, "global ops"))
	ops.ToolFilter = ToolFilter{Include: []string{"read", "write"}}
	require.NoError(t, store.Put(ctx, "", ops))
	require.NoError(t, store.Put(ctx, "alice", catalogConfig("search", userCatalogServer(t, "alice search"))))
	require.NoError(t, store.Put(ctx, "alice", catalogConfig("notes", userCatalogServer(t, "alice notes"))))
	return store
}

func filterCall(namespace, name string) *agents.ToolCall {
	return &agents.ToolCall{Principal: agents.Principal{Namespace: namespace}, FunctionCallMessage: &responses.FunctionCallMessage{Name: name, Arguments: "{}"}}
}

func toolsByName(tools []agents.Tool) map[string]agents.Tool {
	byName := map[string]agents.Tool{}
	for _, tool := range tools {
		byName[tool.GetToolDescriptor().ToolUnion.OfFunction.Name] = tool
	}
	return byName
}

// listedFilters lists the client's servers for namespace, globals and the
// namespace's own, by "namespace/name".
func listedFilters(t *testing.T, client *Client, namespace string) map[string]ToolFilter {
	t.Helper()
	resolved, err := client.listServerConfigs(t.Context(), agents.Scope{Principal: agents.Principal{Namespace: namespace}})
	require.NoError(t, err)
	require.Empty(t, resolved.invalid)
	listed := map[string]ToolFilter{}
	for _, config := range resolved.configs {
		listed[config.Namespace+"/"+config.Name] = config.ToolFilter
	}
	return listed
}

func TestOnlyListsOnlyNamedServersAndTools(t *testing.T) {
	ctx := t.Context()
	store := filterFixture(t)
	servers := map[string]ToolFilter{
		"docs":    {},                                     // every tool
		"ops":     {Include: []string{"write", "hidden"}}, // hidden is outside the server's own filter
		"notes":   {Include: []string{"read"}},            // alice's own server
		"missing": {Include: []string{"read"}},
	}
	whole := NewClient(store)
	client := whole.Only(servers)
	servers["search"] = ToolFilter{} // later changes to the caller's map do not apply

	// Named servers of either scope are kept and narrowed; alice's unnamed search is dropped.
	require.Equal(t, map[string]ToolFilter{
		"/docs":       {},
		"/ops":        {Include: []string{"write", "hidden"}, Exclude: []string{"hidden"}},
		"alice/notes": {Include: []string{"read"}},
	}, listedFilters(t, client, "alice"))

	statuses, tools, err := client.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Equal(t, []agents.ConnectorStatus{
		agents.ConnectedConnectorStatus("docs", 3),
		agents.ConnectedConnectorStatus("ops", 1),
		agents.ConnectedConnectorStatus("notes", 1),
	}, statuses)
	byName := toolsByName(tools)
	require.Contains(t, byName, "ops__write")
	require.NotContains(t, byName, "ops__read")
	output, err := byName["ops__write"].Execute(ctx, filterCall("alice", "ops__write"))
	require.NoError(t, err)
	require.Contains(t, *output.Output.OfString, "global ops")
	output, err = byName["notes__read"].Execute(ctx, filterCall("alice", "notes__read"))
	require.NoError(t, err)
	require.Contains(t, *output.Output.OfString, "alice notes")

	// Execution re-lists through the picks, so tools and servers left out are
	// not callable; the client Only came from is not narrowed.
	unfiltered := map[string]*agents.BaseTool{}
	_, tools, err = whole.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	for name, tool := range toolsByName(tools) {
		unfiltered[name] = tool.GetToolDescriptor()
	}
	_, err = client.CallTool(ctx, unfiltered["ops__read"], filterCall("alice", "ops__read"))
	require.ErrorContains(t, err, "excluded by the current filter")
	_, err = client.CallTool(ctx, unfiltered["notes__write"], filterCall("alice", "notes__write"))
	require.ErrorContains(t, err, "excluded by the current filter")
	_, err = client.CallTool(ctx, unfiltered["search__read"], filterCall("alice", "search__read"))
	require.ErrorContains(t, err, "no longer configured")

	// No tools in common leaves the server connected with none, never all of them.
	hidden := whole.Only(map[string]ToolFilter{"ops": {Include: []string{"hidden"}}})
	statuses, tools, err = hidden.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "bob"}})
	require.NoError(t, err)
	require.Equal(t, []agents.ConnectorStatus{agents.ConnectedConnectorStatus("ops", 0)}, statuses)
	require.Empty(t, tools)

	// An empty map lists nothing, and so does a missing store.
	require.Empty(t, listedFilters(t, whole.Only(nil), "alice"))
	statuses, _, err = NewClient(nil).Only(map[string]ToolFilter{"docs": {}}).ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Empty(t, statuses)
}

func TestOnlyNamesGlobalAndNamespaceServersAlike(t *testing.T) {
	ctx := t.Context()
	store := filterFixture(t)
	whole := NewClient(store.withGlobals(catalogConfig("wiki", catalogServer(t, "inline wiki"))))

	// One map picks globals, inline or stored, and alice's own; a name left
	// out drops the global and alice's server of that name alike.
	client := whole.Only(map[string]ToolFilter{"docs": {}, "wiki": {Include: []string{"read"}}, "notes": {Include: []string{"read"}}})
	statuses, tools, err := client.ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	require.Equal(t, []agents.ConnectorStatus{
		agents.ConnectedConnectorStatus("docs", 3),
		agents.ConnectedConnectorStatus("wiki", 1),
		agents.ConnectedConnectorStatus("notes", 1),
	}, statuses)
	output, err := toolsByName(tools)["wiki__read"].Execute(ctx, filterCall("alice", "wiki__read"))
	require.NoError(t, err)
	require.Contains(t, *output.Output.OfString, "inline wiki")

	// A kept global still shadows the user's server with the same name.
	_, tools, err = whole.Only(map[string]ToolFilter{"search": {}}).ListTools(ctx, agents.Scope{Principal: agents.Principal{Namespace: "alice"}})
	require.NoError(t, err)
	output, err = toolsByName(tools)["search__read"].Execute(ctx, filterCall("alice", "search__read"))
	require.NoError(t, err)
	require.Contains(t, *output.Output.OfString, "global search")
}

func TestToolFilterNarrowAllowsOnlyToolsBothAllow(t *testing.T) {
	names := []string{"a", "b", "c", "d"}
	filters := []ToolFilter{
		{},
		{Include: []string{"a", "b"}},
		{Include: []string{"b", "c"}, Exclude: []string{"c"}},
		{Include: []string{"d"}},
		{Exclude: []string{"a"}},
	}
	for _, f := range filters {
		for _, g := range filters {
			narrowed := f.narrow(g)
			for _, name := range names {
				require.Equal(t, f.allows(name) && g.allows(name), narrowed.allows(name), "%+v narrowed by %+v, tool %s", f, g, name)
			}
		}
	}
}

// Narrowing a narrowed client never brings back what the first Only left out.
func TestOnlyNarrowsFurther(t *testing.T) {
	client := NewClient(filterFixture(t)).
		Only(map[string]ToolFilter{"docs": {Include: []string{"a", "b"}}, "notes": {}}).
		Only(map[string]ToolFilter{"docs": {Include: []string{"b", "c"}}, "search": {}})
	listed := listedFilters(t, client, "alice")
	require.Len(t, listed, 1)
	docs, ok := listed["/docs"]
	require.True(t, ok, "%v", listed)
	require.True(t, docs.allows("b"))
	require.False(t, docs.allows("a"))
	require.False(t, docs.allows("c"))
}
