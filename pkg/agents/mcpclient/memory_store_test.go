package mcpclient

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

// memoryStore is the kind of Store a host writes: the developer's servers,
// kept under the empty namespace, beside each namespace's own. Put validates
// as a host's routes would, through ValidateServerConfig, and the developer's
// servers shadow a namespace's own of the same name.
type memoryStore struct {
	mu      sync.Mutex
	servers map[string]map[string]ServerConfig // namespace → name → config
}

var _ Store = (*memoryStore)(nil)

func newTestStore(t *testing.T) *memoryStore {
	t.Helper()
	return &memoryStore{servers: map[string]map[string]ServerConfig{}}
}

// Put saves config as namespace's own, or as the developer's for "".
func (s *memoryStore) Put(_ context.Context, namespace string, config ServerConfig) error {
	config.Namespace = namespace
	if err := ValidateServerConfig(config); err != nil {
		return err
	}
	if config.CredentialsProvider != nil && namespace != "" {
		return errors.New("a namespace's server cannot have a credentials provider")
	}
	copy, err := cloneServerConfig(config)
	if err != nil {
		return err
	}
	s.putRaw(namespace, copy)
	return nil
}

// putRaw saves config unchecked, as a store holding a record that went bad.
func (s *memoryStore) putRaw(namespace string, config ServerConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	config.Namespace = namespace
	if s.servers[namespace] == nil {
		s.servers[namespace] = map[string]ServerConfig{}
	}
	s.servers[namespace][config.Name] = config
}

// Delete removes one of namespace's servers; an absent one is no error.
func (s *memoryStore) Delete(_ context.Context, namespace, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.servers[namespace], name)
	return nil
}

// ListServerConfigs lists the developer's servers, then namespace's own that
// none of them shadows, each by name.
func (s *memoryStore) ListServerConfigs(ctx context.Context, scope agents.Scope) ([]ServerConfig, error) {
	namespace := scope.Principal.Namespace
	s.mu.Lock()
	defer s.mu.Unlock()
	scopes := []string{""}
	if namespace != "" {
		scopes = append(scopes, namespace)
	}
	configs := []ServerConfig{}
	for _, scope := range scopes {
		var names []string
		for name := range s.servers[scope] {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if _, shadowed := s.servers[""][name]; scope != "" && shadowed {
				continue
			}
			configs = append(configs, s.servers[scope][name])
		}
	}
	return configs, ctx.Err()
}

// withGlobals adds the developer's servers to s and returns it.
func (s *memoryStore) withGlobals(configs ...ServerConfig) *memoryStore {
	for _, config := range configs {
		s.putRaw("", config)
	}
	return s
}

// namespaceStore lists another namespace's servers whatever it is asked for,
// as a store with a broken query would.
type namespaceStore struct {
	store *memoryStore
	as    string
}

func (s namespaceStore) ListServerConfigs(ctx context.Context, scope agents.Scope) ([]ServerConfig, error) {
	scope.Principal.Namespace = s.as
	return s.store.ListServerConfigs(ctx, scope)
}
