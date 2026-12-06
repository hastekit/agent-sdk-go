package mcpclient

import "slices"

// Only returns a client with only the servers named in servers, each narrowed
// by its ToolFilter, global or the namespace's, so an agent can take part of a
// catalog instead of all of it:
//
//	picked := client.Only(map[string]mcpclient.ToolFilter{
//		"docs":   {},                                         // every tool it exposes
//		"github": {Include: []string{"get_issue", "search_issues"}},
//	})
//
// Tool names are the server's original names, before any ToolPrefix. A tool
// filter narrows the server's own ServerConfig.ToolFilter and can never
// restore a tool it excludes; an empty ToolFilter keeps the server's tools as
// they are. Per-run MCPSelection.Tools narrows a user's server further.
//
// A server or tool left out is neither listed nor callable through the
// returned client. A name the catalog lacks is ignored, since a catalog can
// change at run time. An empty map leaves no servers. Calling Only on a
// narrowed client narrows it further. The returned client shares this one's
// connections and caches; give NewHandler the whole one.
func (c *Client) Only(servers map[string]ToolFilter) *Client {
	narrowed := *c
	// Copy so later changes to the caller's map or slices cannot widen it.
	narrowed.only = make(map[string]ToolFilter, len(servers))
	for name, tools := range servers {
		tools = ToolFilter{Include: slices.Clone(tools.Include), Exclude: slices.Clone(tools.Exclude)}
		if c.only != nil {
			kept, ok := c.only[name]
			if !ok {
				continue
			}
			tools = kept.narrow(tools)
		}
		narrowed.only[name] = tools
	}
	return &narrowed
}

// picked narrows configs to the client's picks, if it has any.
func (c *Client) picked(configs []ServerConfig) []ServerConfig {
	if c.only == nil {
		return configs
	}
	kept := make([]ServerConfig, 0, len(configs))
	for _, config := range configs {
		tools, named := c.only[config.Name]
		if !named {
			continue
		}
		config.ToolFilter = config.ToolFilter.narrow(tools)
		kept = append(kept, config)
	}
	return kept
}

// narrow returns a filter that allows only the tools both f and g allow.
func (f ToolFilter) narrow(g ToolFilter) ToolFilter {
	result := ToolFilter{Exclude: append(slices.Clone(f.Exclude), g.Exclude...)}
	switch {
	case len(g.Include) == 0:
		result.Include = slices.Clone(f.Include)
	case len(f.Include) == 0:
		result.Include = slices.Clone(g.Include)
	default:
		// Keep g's list and exclude the names f does not include. An empty
		// intersection then allows nothing, rather than reading as "all tools".
		result.Include = slices.Clone(g.Include)
		for _, name := range g.Include {
			if !slices.Contains(f.Include, name) {
				result.Exclude = append(result.Exclude, name)
			}
		}
	}
	return result
}
