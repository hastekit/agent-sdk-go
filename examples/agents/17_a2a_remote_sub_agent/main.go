// A main agent with a remote sub-agent: an agent that runs somewhere else and
// is reached over the A2A protocol.
//
// The remote agent can be any A2A agent. To try it against one of this SDK's,
// start the server of ../16_a2a_adk (go run . in that directory), which serves
// an Echo agent at the URL below, then run this with OPENAI_API_KEY set.
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	hastekit "github.com/hastekit/agent-sdk-go"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/history"
	"github.com/hastekit/agent-sdk-go/pkg/agents/tools"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

func main() {
	client := hastekit.NewLLMClient([]hastekit.ProviderConfig{
		{
			ProviderName: hastekit.ProviderOpenAI,
			ApiKeys: []*hastekit.APIKeyConfig{
				{Name: "Key 1", APIKey: os.Getenv("OPENAI_API_KEY")},
			},
		},
	})

	url := os.Getenv("REMOTE_AGENT_URL")
	if url == "" {
		url = "http://127.0.0.1:8087/api/agui/a2a/Echo"
	}

	// The remote agent: where its card is, and what to send with each call.
	// Nothing is sent until the model first calls the tool.
	support, err := tools.NewRemoteAgent(tools.RemoteAgentOptions{
		Name: "support",
		URL:  url,
		Headers: func(_ context.Context, call *agents.ToolCall) (map[string]string, error) {
			headers := map[string]string{}
			if key := os.Getenv("REMOTE_AGENT_API_KEY"); key != "" {
				headers["Authorization"] = "Bearer " + key
			}
			// call.Principal.Namespace is the run's namespace, should the remote agent
			// need to know which tenant is asking.
			return headers, nil
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	defer support.Close()

	agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
		Name:        "Assistant",
		Instruction: hastekit.NewPrompt("You are a helpful assistant. Ask the support agent about anything to do with the product."),
		LLM:         client.Model("OpenAI/gpt-4.1-mini"),
		Tools: []agents.Tool{
			// To the model it is a tool like any sub-agent's: it sends a
			// message and reads the remote agent's answer. For work too long
			// to wait on, tools.NewAsyncRemoteAgentTool takes the same
			// arguments and delivers the answer when it is ready.
			tools.NewRemoteAgentTool(
				"ask_support",
				"Ask the support agent, which knows the product's documentation and known issues.",
				support,
				tools.SubAgentContextModeIsolated,
			),
		},
	})

	handle, err := agent.Execute(context.Background(), &agents.AgentInput{
		Message: history.Message{
			Messages: []responses.InputMessageUnion{
				responses.UserMessage("Ask support how to reset a password, and tell me what it says."),
			},
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	out, err := handle.Result()
	if err != nil {
		log.Fatal(err)
	}
	for _, message := range out.Output {
		if message.OfOutputMessage == nil || message.OfOutputMessage.Content == nil {
			continue
		}
		for _, content := range *message.OfOutputMessage.Content {
			if content.OfOutputText != nil {
				fmt.Println(content.OfOutputText.Text)
			}
		}
	}
}
