package mcpclient

import (
	"context"
	"errors"
	"fmt"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

// Store is where a Client gets its MCP servers. The client reads it on every
// listing and every call, so servers added at run time appear on the next run.
//
// The SDK's stores, InlineStore and FileStore, serve the same servers to every
// namespace. The run's principal is passed through so a host's own Store can add
// servers for one namespace or principal, such as from a database; such a
// server sets Namespace to that namespace, and is held to user rules (see
// ValidateServerConfig).
//
// A definition that fails validation, or a name listed twice, fails only its
// own connector. Implementations must be safe for concurrent callers.
type Store interface {
	ListServerConfigs(ctx context.Context, who agents.Principal) ([]ServerConfig, error)
}

// InlineStore serves servers written in code to every namespace. Only
// definitions written in code may carry a CredentialsProvider.
type InlineStore struct {
	configs []ServerConfig
	err     error
}

var _ Store = (*InlineStore)(nil)

// NewInlineStore copies configs, so later changes to the caller's maps and
// slices do not apply. Each must leave Namespace empty. Servers written in
// code are checked here, so an invalid or duplicate one fails every listing.
func NewInlineStore(configs ...ServerConfig) *InlineStore {
	store := &InlineStore{}
	names := map[string]bool{}
	for _, config := range configs {
		copy, err := cloneServerConfig(config)
		switch {
		case err != nil:
		case copy.Namespace != "":
			err = fmt.Errorf("inline MCP server %q must leave its namespace empty", copy.Name)
		case names[copy.Name]:
			err = fmt.Errorf("duplicate MCP server %q", copy.Name)
		default:
			err = validateServerConfig(copy)
		}
		names[copy.Name] = true
		if err != nil {
			store.err = errors.Join(store.err, err)
			continue
		}
		store.configs = append(store.configs, copy)
	}
	return store
}

// ListServerConfigs returns the same servers whatever the namespace.
func (s *InlineStore) ListServerConfigs(ctx context.Context, _ agents.Principal) ([]ServerConfig, error) {
	if s.err != nil {
		return nil, s.err
	}
	return append([]ServerConfig{}, s.configs...), ctx.Err()
}
