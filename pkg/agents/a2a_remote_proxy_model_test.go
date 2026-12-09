package agents

import (
	"testing"

	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
	"github.com/stretchr/testify/require"
)

// What a proxy's model sends is what the user has said since an agent last
// answered: no notes written for a model, and no other agent's work.
func TestRemoteAgentModelSendsWhatIsUnanswered(t *testing.T) {
	user := func(text string) responses.InputMessageUnion {
		return responses.InputMessageUnion{OfEasyInput: &responses.EasyMessage{Role: constants.RoleUser, Content: responses.EasyInputContentUnion{OfString: &text}}}
	}
	assistant := func(text string) responses.InputMessageUnion {
		return responses.InputMessageUnion{OfOutputMessage: &responses.OutputMessage{Role: constants.RoleAssistant, Content: &responses.OutputContent{{OfOutputText: &responses.OutputTextContent{Text: text}}}}}
	}
	call := func(id, name string) responses.InputMessageUnion {
		return responses.InputMessageUnion{OfFunctionCall: &responses.FunctionCallMessage{CallID: id, Name: name, Arguments: `{}`}}
	}
	output := func(id, text string) responses.InputMessageUnion {
		return responses.InputMessageUnion{OfFunctionCallOutput: &responses.FunctionCallOutputMessage{CallID: id, Output: responses.FunctionCallOutputContentUnion{OfString: &text}}}
	}
	steering := responses.InputMessageUnion{OfInputMessage: &responses.InputMessage{Role: constants.RoleUser, Content: responses.InputContent{
		{OfInputText: &responses.InputTextContent{Text: "[The message above arrived from the user while this run was already in progress, rather than at the start of it. Treat it as their most recent instruction: account for it before deciding the next step, and let it override earlier instructions where the two conflict.]"}},
	}}}
	require.True(t, history.IsSteeringNotice(steering.OfInputMessage.Content[0].OfInputText.Text), "the note is the one the history layer adds")
	budget := *budgetReminder(1)
	image := responses.InputMessageUnion{OfInputMessage: &responses.InputMessage{Role: constants.RoleUser, Content: responses.InputContent{
		{OfInputImage: &responses.InputImageContent{}},
	}}}

	for name, test := range map[string]struct {
		input []responses.InputMessageUnion
		said  string
	}{
		"a turn": {
			input: []responses.InputMessageUnion{user("reset my password")},
			said:  "reset my password",
		},
		"only what was said since the last answer": {
			input: []responses.InputMessageUnion{user("reset my password"), assistant("Which account?"), user("ops@acme.test")},
			said:  "ops@acme.test",
		},
		"messages that came during the last answer, together": {
			input: []responses.InputMessageUnion{user("reset my password"), assistant("Done."), user("and on mobile?"), steering, user("and the web?"), steering},
			said:  "and on mobile?\n\nand the web?",
		},
		"the turn another agent handed over": {
			input: []responses.InputMessageUnion{
				user("what is the weather?"), call("w1", "get_weather"), output("w1", "Sunny"), assistant("It is sunny."),
				user("ask support about my password"), call("h1", "transfer_to_support"), output("h1", "Transferred."),
			},
			said: "ask support about my password",
		},
		"no notes written for a model": {
			input: []responses.InputMessageUnion{user("reset my password"), budget},
			said:  "reset my password",
		},
		"nothing, when a turn has no text": {
			input: []responses.InputMessageUnion{image},
		},
	} {
		t.Run(name, func(t *testing.T) {
			said, count := unanswered(&responses.Request{Input: responses.InputUnion{OfInputMessageList: test.input}})
			require.Equal(t, test.said, said)
			require.Equal(t, len(test.input), count)
		})
	}
}
