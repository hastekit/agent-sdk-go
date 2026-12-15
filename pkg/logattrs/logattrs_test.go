package logattrs

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
)

// Records carry the attributes of the context they are logged with; a later
// attribute replaces one of the same key, and other contexts are untouched.
func TestHandlerWritesTheContextsAttributes(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(Handler(slog.NewJSONHandler(&out, nil))).With("service", "s")

	run := With(context.Background(), slog.String("run_id", "r1"), slog.String("agent", "a"))
	child := With(run, slog.String("run_id", "r2"), slog.String("tool", "search"))
	logger.InfoContext(run, "in run")
	logger.InfoContext(child, "in child")
	logger.InfoContext(context.Background(), "outside")
	logger.Info("no context")

	var lines []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, m)
	}
	if len(lines) != 4 {
		t.Fatalf("lines = %v", lines)
	}
	if lines[0]["run_id"] != "r1" || lines[0]["agent"] != "a" || lines[0]["service"] != "s" {
		t.Errorf("in run: %v", lines[0])
	}
	if lines[1]["run_id"] != "r2" || lines[1]["agent"] != "a" || lines[1]["tool"] != "search" {
		t.Errorf("in child: %v", lines[1])
	}
	if bytes.Count(out.Bytes(), []byte(`"run_id"`)) != 2 {
		t.Errorf("run_id written more than once a line: %s", out.String())
	}
	for _, m := range lines[2:] {
		if _, ok := m["run_id"]; ok {
			t.Errorf("outside a run: %v", m)
		}
	}
	if With(run) != run {
		t.Error("With of nothing made a new context")
	}
}
