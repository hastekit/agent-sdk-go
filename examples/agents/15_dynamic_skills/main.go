// Run from the repository root with OPENAI_API_KEY set. Add -serve to try
// the embedded UI at http://localhost:8080 instead of running one turn.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"

	hastekit "github.com/hastekit/agent-sdk-go"
	"github.com/hastekit/agent-sdk-go/pkg/agents"
	"github.com/hastekit/agent-sdk-go/pkg/agents/prompts"
	"github.com/hastekit/agent-sdk-go/pkg/agents/skills"
	"github.com/hastekit/agent-sdk-go/pkg/agui/web"
)

func main() {
	serve := flag.Bool("serve", false, "serve the embedded UI")
	root := flag.String("skills", "./examples/agents/15_dynamic_skills/skills", "skills folder")
	flag.Parse()

	// One folder per skill. Every namespace sees the same skills, and the
	// folder is read at the start of each run, so a skill added to it appears
	// without rebuilding the agent. skills.NewFSStore reads an embed.FS the
	// same way.
	skillStore, err := skills.NewDirStore(*root)
	if err != nil {
		log.Fatal(err)
	}

	client := hastekit.NewLLMClient([]hastekit.ProviderConfig{{ProviderName: hastekit.ProviderOpenAI, ApiKeys: []*hastekit.APIKeyConfig{{APIKey: os.Getenv("OPENAI_API_KEY")}}}})
	agent, err := hastekit.NewAgent(&hastekit.AgentConfig{
		Name: "ReleaseAssistant", LLM: client.Model("OpenAI/gpt-4.1-mini"),
		Instruction: hastekit.NewPrompt("Help prepare releases. Read relevant skills before answering.", prompts.WithResolver(prompts.DefaultResolvers()...)),
		SkillClient: hastekit.NewSkillClient(skillStore),
	})
	if err != nil {
		log.Fatal(err)
	}
	if *serve {
		registry := hastekit.NewRegistry()
		if err := registry.Register(agent); err != nil {
			log.Fatal(err)
		}
		log.Fatal(web.Serve(":8080", agents.StaticRegistry(registry)))
	}

	// A run can turn any of the store's skills off.
	selection := hastekit.SkillSelection{Disable: []string{"writing"}}
	catalog, err := agent.ListSkills(context.Background(), agents.Principal{Namespace: "default"}, selection)
	if err != nil {
		log.Fatal(err)
	}
	for _, skill := range catalog {
		fmt.Printf("%s: enabled=%t\n", skill.Name, skill.Enabled)
	}
	result, err := agent.Run(context.Background(), &hastekit.Input{
		Principal: agents.Principal{Namespace: "default"},
		Skills:    selection, Message: hastekit.UserTurn("What should we check before shipping a release?"),
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Text())
}
