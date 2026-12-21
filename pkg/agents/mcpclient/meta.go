package mcpclient

import (
	"github.com/hastekit/agent-sdk-go/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Resolve into new containers so cached tools can execute concurrently without
// retaining another run's values. A string whose template names a value the
// call does not have resolves to "": what one turn carries, another may not.
func resolveMeta(base mcp.Meta, data map[string]any) mcp.Meta {
	if base == nil {
		return nil
	}
	out := make(mcp.Meta, len(base))
	for key, value := range base {
		out[key] = resolveMetaValue(value, data)
	}
	return out
}

func resolveMetaValue(value any, data map[string]any) any {
	switch value := value.(type) {
	case string:
		return resolveOptional(value, data)
	case map[string]any:
		return map[string]any(resolveMeta(mcp.Meta(value), data))
	case mcp.Meta:
		return resolveMeta(value, data)
	case map[string]string:
		out := make(map[string]string, len(value))
		for k, v := range value {
			out[k] = resolveOptional(v, data)
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = resolveMetaValue(item, data)
		}
		return out
	case []string:
		out := make([]string, len(value))
		for i, item := range value {
			out[i] = resolveOptional(item, data)
		}
		return out
	default:
		return value
	}
}

// resolveOptional fills s in from data, or is empty when data lacks what s names.
func resolveOptional(s string, data map[string]any) string {
	resolved, err := utils.ResolveTemplate(s, data)
	if err != nil {
		return ""
	}
	return resolved
}
