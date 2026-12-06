package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FileStore keeps one JSON file per server definition under a root folder:
//
//	<root>/system/<name>.json            global servers
//	<root>/user/<namespace>/<name>.json  each namespace's own
//
// Every listing reads the folder again, so a definition saved by any process
// sharing the folder appears on the next run. Definitions can hold secrets
// (headers, OAuth client secrets), so files are written readable by their
// owner alone.
type FileStore struct {
	root string
}

var _ MutableStore = (*FileStore)(nil)

// NewFileStore keeps definitions under root, creating it if needed.
func NewFileStore(root string) (*FileStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("MCP store root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, err
	}
	return &FileStore{root: absolute}, nil
}

// dir is the folder of namespace's definitions.
func (s *FileStore) dir(namespace string) (string, error) {
	if !validPathName(namespace) {
		return "", fmt.Errorf("invalid MCP namespace %q", namespace)
	}
	if namespace == SystemNamespace {
		return filepath.Join(s.root, "system"), nil
	}
	return filepath.Join(s.root, "user", namespace), nil
}

// ListServerConfigs reads the namespace's definitions, ordered by name. A
// file that is not a valid definition is listed by name alone.
func (s *FileStore) ListServerConfigs(ctx context.Context, namespace string, _ map[string]any) ([]ServerConfig, error) {
	dir, err := s.dir(namespace)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []ServerConfig{}, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	configs := []ServerConfig{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !entry.Type().IsRegular() || !validPathName(name) {
			continue
		}
		var config ServerConfig
		if data, err := os.ReadFile(filepath.Join(dir, entry.Name())); err != nil || json.Unmarshal(data, &config) != nil {
			config = ServerConfig{}
		}
		// The file's path says which server and namespace it is.
		config.Name, config.Namespace = name, ""
		configs = append(configs, config)
	}
	sort.Slice(configs, func(i, j int) bool { return configs[i].Name < configs[j].Name })
	return configs, nil
}

// Put validates config and saves it as the namespace's definition of its name.
func (s *FileStore) Put(ctx context.Context, namespace string, config ServerConfig) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := s.dir(namespace)
	if err != nil {
		return err
	}
	if namespace == SystemNamespace {
		config.Namespace = ""
	} else {
		config.Namespace = namespace
	}
	if err := validateStoredConfig(config); err != nil {
		return err
	}
	config.Namespace = ""
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return errors.New("MCP server config must be JSON serializable")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, config.Name+".json"), data, 0o600)
}

// Delete removes the namespace's definition; removing an absent one succeeds.
func (s *FileStore) Delete(ctx context.Context, namespace, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := s.dir(namespace)
	if err != nil {
		return err
	}
	if !validPathName(name) {
		return fmt.Errorf("invalid MCP server name %q", name)
	}
	err = os.Remove(filepath.Join(dir, name+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// validateStoredConfig checks a definition a store is to keep: one written in
// code alone may carry a credentials provider.
func validateStoredConfig(config ServerConfig) error {
	if err := validateServerConfig(config); err != nil {
		return err
	}
	if config.CredentialsProvider != nil {
		return errors.New("an MCP server's credentials provider is for definitions written in code (WithInlineServers); a store cannot keep one")
	}
	return nil
}

// validPathName reports whether s can name a file or folder: one path
// element, no surrounding space.
func validPathName(s string) bool {
	return s != "" && len(s) <= 128 && s == strings.TrimSpace(s) && s != "." && s != ".." &&
		!strings.ContainsAny(s, "/\\\x00")
}
