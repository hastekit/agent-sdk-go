package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

// FileStore serves the servers defined in one JSON file to every namespace:
//
//	{
//	  "servers": [
//	    {"name": "docs", "endpoint": "https://docs.example/mcp"},
//	    {"name": "files", "transport": "stdio", "command": ["mcp-files", "/data"]}
//	  ]
//	}
//
// Each entry is a ServerConfig and must leave namespace empty. The file is
// read on every listing, so edits apply on the next run without a restart; a
// file that cannot be read or parsed fails the listing. Definitions can hold secrets (headers, OAuth client secrets),
// so keep the file readable by its owner alone.
type FileStore struct {
	path string
}

var _ Store = (*FileStore)(nil)

// fileConfig is the file's layout.
type fileConfig struct {
	Servers []ServerConfig `json:"servers"`
}

// NewFileStore reads servers from path, an existing file.
func NewFileStore(path string) (*FileStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("MCP config file path is required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("MCP config file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("MCP config file %q is not a regular file", path)
	}
	return &FileStore{path: path}, nil
}

// ListServerConfigs reads the file again and returns its servers, whatever
// the namespace.
func (s *FileStore) ListServerConfigs(ctx context.Context, _ agents.Principal) ([]ServerConfig, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return nil, fmt.Errorf("read MCP config file: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file fileConfig
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("parse MCP config file %s: %w", s.path, err)
	}
	for _, config := range file.Servers {
		if config.Namespace != "" {
			return nil, fmt.Errorf("MCP config file server %q must leave its namespace empty", config.Name)
		}
	}
	if file.Servers == nil {
		file.Servers = []ServerConfig{}
	}
	return file.Servers, nil
}
