package agents

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/bytedance/sonic"
	"github.com/hastekit/agent-sdk-go/pkg/agents/internal/bm25"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

type ToolSearchTool struct {
	*BaseTool
	deferredTools []Tool

	// The BM25 index over the deferred tools, built on the first keyword
	// search: most runs never search. searchable maps an index document back
	// to its tool, since a tool with no function schema is not indexed.
	indexOnce  sync.Once
	index      *bm25.Index
	searchable []*responses.FunctionTool
}

type ToolSearchInput struct {
	Query      string `json:"query"`
	MaxResults int    `json:"max_results"`
}

func NewToolSearchTool(deferredTools []Tool) *ToolSearchTool {
	return &ToolSearchTool{
		BaseTool: &BaseTool{
			ToolUnion: responses.ToolUnion{
				OfFunction: &responses.FunctionTool{
					Name:        "ToolSearch",
					Description: utils.Ptr("Activates deferred tools so they can be called. Use \"select:<name>[,<name>...]\" when you know the tools' names, or \"search:<keywords>\" to find tools by what they do."),
					Parameters: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"query": map[string]string{
								"type":        "string",
								"description": "Either \"select:<name>[,<name>...]\" to activate tools by exact name, or \"search:<keywords>\" to activate the tools that best match a description of what you need (e.g. \"search:post a message to a slack channel\"). Plain keywords without a prefix are searched too.",
							},
							"max_results": map[string]any{
								"type":        "integer",
								"description": "For search: the most tools to activate, best matches first. Default is 5.",
							},
						},
						"required": []string{"query"},
					},
					Strict: nil,
				},
			},
			RequiresApproval: false,
			Deferred:         false,
		},
		deferredTools: deferredTools,
	}
}

func (t *ToolSearchTool) Execute(ctx context.Context, params *ToolCall) (*ToolCallResponse, error) {
	var in ToolSearchInput
	err := sonic.Unmarshal([]byte(params.Arguments), &in)
	if err != nil {
		return nil, err
	}

	var toolNames, unknown []string
	query := strings.TrimSpace(in.Query)
	switch {
	case strings.HasPrefix(query, selectPrefix):
		// Absolute selection: activate exactly the named tools.
		for _, name := range strings.Split(strings.TrimPrefix(query, selectPrefix), ",") {
			name = strings.TrimSpace(name)
			if name == "" || slices.Contains(toolNames, name) || slices.Contains(unknown, name) {
				continue
			}
			if t.hasDeferred(name) {
				toolNames = append(toolNames, name)
			} else {
				unknown = append(unknown, name)
			}
		}
	default:
		// search:<keywords>, or bare keywords: rank the deferred tools by
		// relevance. Bare keywords are searched too, since a model that drops
		// the prefix still means a search, and activating nothing would leave
		// it with no tools and no reason why.
		toolNames = t.keywordSearch(strings.TrimPrefix(query, searchPrefix), in.MaxResults)
	}

	var output string
	if len(toolNames) == 0 {
		output = "No matching deferred tools found for query: " + in.Query
	} else {
		output = "Activated tools: " + strings.Join(toolNames, ",")
	}
	if len(unknown) > 0 {
		output += "\nNo deferred tool is named: " + strings.Join(unknown, ",") + `. Use "search:<keywords>" to find tools by what they do.`
	}

	return &ToolCallResponse{
		FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
			ID:     params.ID,
			CallID: params.CallID,
			Output: responses.FunctionCallOutputContentUnion{
				OfString: utils.Ptr(output),
			},
		},
		StateUpdates: map[string]string{
			"activated_deferred_tools": mergeActivated(params.State["activated_deferred_tools"], toolNames),
		},
	}, nil
}

// Query prefixes ToolSearch understands.
const (
	selectPrefix = "select:"
	searchPrefix = "search:"
)

// hasDeferred reports whether name is one of the deferred tools.
func (t *ToolSearchTool) hasDeferred(name string) bool {
	for _, tool := range t.deferredTools {
		if functionName(tool) == name {
			return true
		}
	}
	return false
}

// mergeActivated appends added to the comma-separated names earlier ToolSearch
// calls in the run already activated, skipping any already there, in order.
//
// The loop copies StateUpdates over the run's state key by key, so writing only
// this call's names would replace the earlier activations: a model that
// searched twice would lose the first search's tools on its next request.
func mergeActivated(prior string, added []string) string {
	var names []string
	for _, name := range strings.Split(prior, ",") {
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range added {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return strings.Join(names, ",")
}

// Field weights for the BM25 index. A query word that is part of a tool's
// name says more about the tool than one in its description, and parameter
// text is the weakest signal: it says what a tool takes, not what it does.
const (
	toolNameWeight        = 3
	toolDescriptionWeight = 1
	toolParameterWeight   = 0.5
)

// keywordSearch ranks the deferred tools against a free-text query and
// returns up to maxResults names (default 5), best first.
//
// A query that is exactly a tool's name puts that tool first. The rest are
// ranked by BM25 over each tool's name, description and parameters (names
// and descriptions), so rare, specific words outweigh ones every tool shares
// and identifiers match by their parts ("get_user_by_id" by "user"). When
// BM25 finds nothing, query words are matched as substrings instead, so a
// fragment such as "calend" still finds a calendar tool.
func (t *ToolSearchTool) keywordSearch(query string, maxResults int) []string {
	if maxResults <= 0 {
		maxResults = 5
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}

	t.indexOnce.Do(t.buildIndex)

	var names []string
	add := func(name string) {
		if len(names) < maxResults && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, schema := range t.searchable {
		if strings.EqualFold(schema.Name, query) {
			add(schema.Name)
		}
	}
	for _, r := range t.index.Search(query, 0) {
		add(t.searchable[r.Doc].Name)
	}
	if len(names) == 0 {
		for _, name := range t.substringSearch(query) {
			add(name)
		}
	}
	return names
}

func (t *ToolSearchTool) buildIndex() {
	var docs [][]bm25.Field
	for _, tool := range t.deferredTools {
		descriptor := tool.GetToolDescriptor()
		if descriptor == nil || descriptor.ToolUnion.OfFunction == nil {
			continue
		}
		schema := descriptor.ToolUnion.OfFunction
		fields := []bm25.Field{{Text: schema.Name, Weight: toolNameWeight}}
		if schema.Description != nil {
			fields = append(fields, bm25.Field{Text: *schema.Description, Weight: toolDescriptionWeight})
		}
		for _, text := range schemaText(schema.Parameters) {
			fields = append(fields, bm25.Field{Text: text, Weight: toolParameterWeight})
		}
		t.searchable = append(t.searchable, schema)
		docs = append(docs, fields)
	}
	t.index = bm25.New(docs)
}

// schemaText collects the property names and descriptions of a JSON schema,
// nested objects and array items included, in a stable order.
func schemaText(schema map[string]any) []string {
	var out []string
	var walk func(node any, depth int)
	walk = func(node any, depth int) {
		m, ok := node.(map[string]any)
		if !ok || depth > 8 {
			return
		}
		if d, ok := m["description"].(string); ok && d != "" {
			out = append(out, d)
		}
		if props, ok := m["properties"].(map[string]any); ok {
			keys := make([]string, 0, len(props))
			for k := range props {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				out = append(out, k)
				walk(props[k], depth+1)
			}
		}
		walk(m["items"], depth+1)
	}
	if schema != nil {
		props, _ := schema["properties"].(map[string]any)
		// The top-level description repeats the tool's own; start at the
		// properties.
		walk(map[string]any{"properties": props}, 0)
	}
	return out
}

// substringSearch ranks the deferred tools by how many query words appear
// anywhere in their name or description, case-insensitively, best first. It
// is the fallback for queries BM25 cannot match word for word.
func (t *ToolSearchTool) substringSearch(query string) []string {
	terms := strings.Fields(strings.ToLower(query))
	type scored struct {
		name  string
		score int
	}
	var matches []scored
	for _, schema := range t.searchable {
		haystack := strings.ToLower(schema.Name)
		if schema.Description != nil {
			haystack += " " + strings.ToLower(*schema.Description)
		}
		score := 0
		for _, term := range terms {
			if strings.Contains(haystack, term) {
				score++
			}
		}
		if score > 0 {
			matches = append(matches, scored{name: schema.Name, score: score})
		}
	}
	// Stable sort keeps declaration order among equally-scored tools.
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].score > matches[j].score })
	names := make([]string, 0, len(matches))
	for _, m := range matches {
		names = append(names, m.name)
	}
	return names
}
