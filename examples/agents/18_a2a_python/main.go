// Agents that speak A2A, in both directions, against agents written with the
// official Python SDK. See README.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	hastekit "github.com/hastekit/agent-sdk-go"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agui/web"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/constants"
	"github.com/hastekit/agent-sdk-go/pkg/gateway/llm/responses"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8087", "listen address")
	currencyURL := flag.String("currency", "http://127.0.0.1:8090", "the Python currency agent's URL")
	noModel := flag.Bool("scripted", os.Getenv("OPENAI_API_KEY") == "", "run the assistant on a script instead of a model")
	flag.Parse()

	// The agent in currency_agent.py. Its card is read on the first call.
	currency, err := agents.NewRemoteAgent(agents.RemoteAgentOptions{Name: "currency", URL: *currencyURL})
	if err != nil {
		log.Fatal(err)
	}
	defer currency.Close()

	// The remote agent as an agent of its own: users chat with it directly.
	direct, err := hastekit.NewRemoteAgentProxy(currency, &hastekit.RemoteAgentProxyConfig{Name: "Currency"})
	if err != nil {
		log.Fatal(err)
	}
	// The remote agent as a sub-agent of one that runs here.
	assistant, err := hastekit.NewAgent(&hastekit.AgentConfig{
		Name:        "Assistant",
		Instruction: hastekit.NewPrompt("You are a helpful assistant. Ask the currency agent for anything to do with currencies, and relay its questions to the user."),
		LLM:         model(*noModel),
		Tools: []agents.Tool{
			agents.NewRemoteAgentTool("ask_currency", "Ask the currency agent to convert an amount.", currency, agents.SubAgentContextModeIsolated),
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	registry := hastekit.NewRegistry()
	for _, agent := range []*hastekit.Agent{direct, assistant} {
		if err := registry.Register(agent); err != nil {
			log.Fatal(err)
		}
	}

	// One handler serves the AG-UI endpoints the React app uses, and A2A for
	// agents elsewhere at /api/agui/a2a/{agent}.
	fmt.Printf("LISTEN http://%s\n", *addr)
	log.Fatal(http.ListenAndServe(*addr, web.Handler(agents.StaticRegistry(registry))))
}

// model is OpenAI's, or one that follows a script and needs no key.
func model(noModel bool) llm.Provider {
	if noModel {
		return scripted{}
	}
	client := hastekit.NewLLMClient([]hastekit.ProviderConfig{{
		ProviderName: hastekit.ProviderOpenAI,
		ApiKeys:      []*hastekit.APIKeyConfig{{Name: "key", APIKey: os.Getenv("OPENAI_API_KEY")}},
	}})
	return client.Model("OpenAI/gpt-4.1-mini")
}

// scripted passes what the user says to the currency agent and repeats its
// answer.
type scripted struct{ llm.Provider }

func (scripted) NewStreamingResponses(_ context.Context, in *responses.Request) (chan *responses.ResponseChunk, error) {
	input := in.Input.OfInputMessageList
	last := input[len(input)-1]
	if note := last.OfInputMessage; note != nil && strings.HasPrefix(note.Content[0].OfInputText.Text, "[The message above") {
		last = input[len(input)-2] // a message that arrived mid-run, and the SDK's note saying so
	}
	var output responses.OutputMessageUnion
	if result := last.OfFunctionCallOutput; result != nil {
		output = agents.ModelCallText("The currency agent says: " + *result.Output.OfString).Output[0]
	} else {
		var said strings.Builder
		if last.OfEasyInput != nil { // a turn that came over A2A
			said.WriteString(*last.OfEasyInput.Content.OfString)
		} else {
			for _, part := range last.OfInputMessage.Content {
				said.WriteString(part.OfInputText.Text)
			}
		}
		output.OfFunctionCall = &responses.FunctionCallMessage{
			ID: responses.NewOutputItemFunctionCallID(), CallID: responses.NewOutputItemFunctionCallID(),
			Name: "ask_currency", Arguments: fmt.Sprintf(`{"message":%q}`, said.String()),
		}
	}
	stream := make(chan *responses.ResponseChunk, 4)
	item := responses.ChunkOutputItemData{Type: "message", Role: constants.RoleAssistant}
	var delta *responses.ResponseChunk
	if call := output.OfFunctionCall; call != nil {
		item = responses.ChunkOutputItemData{Type: "function_call", Id: call.ID, CallID: &call.CallID, Name: &call.Name, Arguments: &call.Arguments}
		delta = &responses.ResponseChunk{OfFunctionCallArgumentsDelta: &responses.ChunkFunctionCall[constants.ChunkTypeFunctionCallArgumentsDelta]{ItemId: call.ID, Delta: call.Arguments}}
	} else {
		item.Id = output.OfOutputMessage.ID
		delta = &responses.ResponseChunk{OfOutputTextDelta: &responses.ChunkOutputText[constants.ChunkTypeOutputTextDelta]{ItemId: item.Id, Delta: (*output.OfOutputMessage.Content)[0].OfOutputText.Text}}
	}
	stream <- &responses.ResponseChunk{OfOutputItemAdded: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemAdded]{Item: item}}
	stream <- delta
	stream <- &responses.ResponseChunk{OfOutputItemDone: &responses.ChunkOutputItem[constants.ChunkTypeOutputItemDone]{Item: item}}
	stream <- &responses.ResponseChunk{OfResponseCompleted: &responses.ChunkResponse[constants.ChunkTypeResponseCompleted]{
		Response: responses.ChunkResponseData{Output: []responses.OutputMessageUnion{output}},
	}}
	close(stream)
	return stream, nil
}
