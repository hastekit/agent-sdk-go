package agents

import (
	"encoding/json"
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/utils"
)

func TestParallelAnnotationOverride(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hints *ToolAnnotations
		want  bool
	}{
		{"unset", nil, false},
		{"read", &ToolAnnotations{ReadOnlyHint: utils.Ptr(true)}, true},
		{"write", &ToolAnnotations{DestructiveHint: utils.Ptr(false)}, false},
		{"destructive", &ToolAnnotations{DestructiveHint: utils.Ptr(true)}, false},
		{"parallel non-read", &ToolAnnotations{ParallelHint: utils.Ptr(true)}, true},
		{"exclusive read", &ToolAnnotations{ParallelHint: utils.Ptr(false), ReadOnlyHint: utils.Ptr(true)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.hints.AllowsParallelExecution(); got != tc.want {
				t.Fatalf("parallel = %v; want %v", got, tc.want)
			}
			// Runtime descriptor serialization must preserve explicit true/false.
			data, err := json.Marshal(tc.hints)
			if err != nil {
				t.Fatal(err)
			}
			var decoded *ToolAnnotations
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.AllowsParallelExecution() != tc.want {
				t.Fatal("lost scheduling annotation")
			}
		})
	}
}
