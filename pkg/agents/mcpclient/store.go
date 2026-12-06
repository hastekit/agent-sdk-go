package mcpclient

import (
	"context"
	"errors"
)

// SystemNamespace is the namespace a Store keeps global servers under. A run's
// namespace is never it: a Client refuses to list for it, and NewHandler to
// manage it.
const SystemNamespace = "system"

// Store lists one namespace's server definitions in one consistent snapshot. A
// Client reads global servers from it under SystemNamespace, and each run's
// own under the run's namespace (see NewClient). FileStore is the SDK's; a
// host can bring its own, such as one over a database, by implementing Store,
// or MutableStore to let NewHandler save definitions to it.
//
// Implementations must keep namespaces apart and be safe for concurrent
// callers. A definition that cannot be read may still be listed by name, with
// no settings: the client then reports it unusable, and its owner can delete
// or replace it.
type Store interface {
	ListServerConfigs(ctx context.Context, namespace string, runContext map[string]any) ([]ServerConfig, error)
}

// MutableStore is a Store that also saves definitions. NewHandler validates
// every definition before it reaches Put, and never writes SystemNamespace.
type MutableStore interface {
	Store
	Put(ctx context.Context, namespace string, config ServerConfig) error
	Delete(ctx context.Context, namespace, name string) error
}

// ErrReadOnlyConfig reports a write to a store that does not persist them.
var ErrReadOnlyConfig = errors.New("MCP configuration is read-only")
