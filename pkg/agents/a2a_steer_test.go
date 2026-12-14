package agents

import (
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/messages"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// A message a task took before it stopped to ask was not written as the
// answer: it is read with the answer, ahead of it, and once.
func TestA2AHeldMessagesAreReadWithTheAnswer(t *testing.T) {
	adapter := &A2A{agent: &Agent{Name: "helper"}, namespace: "tenant"}
	said := func(text string) history.Message {
		return messages.New("a2a", []responses.InputMessageUnion{{OfEasyInput: &responses.EasyMessage{
			Role: constants.RoleUser, Content: responses.EasyInputContentUnion{OfString: &text},
		}}})
	}
	texts := func(input *AgentInput) (out []string) {
		for _, message := range input.Message.Messages {
			out = append(out, *message.OfEasyInput.Content.OfString)
		}
		return out
	}

	adapter.hold("task-1", []history.Message{said("they are on mobile")})
	adapter.hold("task-1", []history.Message{said("and it is urgent")})

	other := &AgentInput{Message: said("for another task")}
	adapter.withHeld(other, a2a.TaskID("task-2"))
	require.Equal(t, []string{"for another task"}, texts(other))

	answer := &AgentInput{Message: said("ops@acme.test")}
	adapter.withHeld(answer, "task-1")
	require.Equal(t, []string{"they are on mobile", "and it is urgent", "ops@acme.test"}, texts(answer))

	again := &AgentInput{Message: said("a later message")}
	adapter.withHeld(again, "task-1")
	require.Equal(t, []string{"a later message"}, texts(again))
}
