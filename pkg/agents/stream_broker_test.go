package agents

import (
	"testing"

	"github.com/google/uuid"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/stretchr/testify/require"
)

// A durable execution is named by its run, never by the thread's stream, which
// every turn on the thread shares — the way hastekit-ai-gateway names its runs.
func TestExecutionIDNamesTheRunNotTheStream(t *testing.T) {
	stream := StreamIDForThread("tenant", "thread")
	turn := func(messageID string) *AgentInput {
		return &AgentInput{Principal: Principal{Namespace: "tenant"}, ThreadID: "thread", StreamID: stream, Message: history.Message{ID: messageID}}
	}

	// Each turn opens with a message of its own, so turns are told apart,
	// while a start repeated for the same message names the same execution.
	first, second := ExecutionID(turn("msg-1")), ExecutionID(turn("msg-2"))
	require.NotEqual(t, stream, first)
	require.NotEqual(t, first, second, "two turns on one thread are two executions")
	require.Equal(t, first, ExecutionID(turn("msg-1")), "a retried start names the same execution")
	require.Equal(t, uuid.NewSHA1(uuid.NameSpaceOID, []byte("tenant\x00thread\x00msg-1")).String(), first,
		"the gateway's name for the same turn")
	require.NotEqual(t, first, ExecutionID(&AgentInput{Principal: Principal{Namespace: "other"}, ThreadID: "thread", Message: history.Message{ID: "msg-1"}}),
		"the namespace is part of the name")

	// With no message id there is nothing to derive from.
	require.NotEqual(t, ExecutionID(turn("")), ExecutionID(turn("")))

	// A run the caller named keeps its name.
	named := turn("msg-1")
	named.RunID = "run-1"
	require.Equal(t, "run-1", ExecutionID(named))
}
