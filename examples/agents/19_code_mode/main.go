// Code mode: the model writes a script that calls the agent's tools, instead
// of calling them one at a time. Finding the largest order here takes a call
// for every customer, but the model makes them all in one turn and reads only
// what its script returns.
//
//	OPENAI_API_KEY=... go run ./examples/agents/19_code_mode
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	hastekit "github.com/hastekit/agent-sdk-go"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
)

type Customer struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type Order struct {
	Item  string  `json:"item"`
	Total float64 `json:"total"`
}

type ListCustomersInput struct{}

type ListOrdersInput struct {
	CustomerID int `json:"customer_id" jsonschema_description:"The customer whose orders to list"`
}

func listCustomers(context.Context, ListCustomersInput) ([]Customer, error) {
	customers := make([]Customer, 20)
	for i := range customers {
		customers[i] = Customer{ID: i + 1, Name: fmt.Sprintf("Customer %d", i+1)}
	}
	return customers, nil
}

func listOrders(_ context.Context, in ListOrdersInput) ([]Order, error) {
	fmt.Println("list_orders for customer", in.CustomerID)
	return []Order{
		{Item: "notebook", Total: float64(in.CustomerID * 7 % 20)},
		{Item: "lamp", Total: float64(in.CustomerID * 13 % 50)},
	}, nil
}

func main() {
	client := hastekit.NewLLMClient([]hastekit.ProviderConfig{{
		ProviderName: hastekit.ProviderOpenAI,
		ApiKeys:      []*hastekit.APIKeyConfig{{Name: "Key 1", APIKey: os.Getenv("OPENAI_API_KEY")}},
	}})

	agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
		Name:        "Sales analyst",
		Instruction: hastekit.NewPrompt("You answer questions about customers and their orders."),
		LLM:         client.Model("OpenAI/gpt-4.1-mini"),
		CodeMode:    &hastekit.CodeModeOptions{},
		Tools: []hastekit.Tool{
			// Read-only tools run at the same time when a script calls them
			// together, with Promise.all.
			hastekit.NewTool(listCustomers,
				hastekit.WithName("list_customers"),
				hastekit.WithDescription("Lists every customer"),
				hastekit.WithReadOnly(true),
			),
			hastekit.NewTool(listOrders,
				hastekit.WithName("list_orders"),
				hastekit.WithDescription("Lists a customer's orders"),
				hastekit.WithReadOnly(true),
			),
		},
	})

	out, err := agent.Run(context.Background(), &agents.AgentInput{
		Principal: agents.Principal{Namespace: "default"},
		Message:   hastekit.UserTurn("Which customer placed the largest single order, and what was it?"),
	})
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
