# Golang Agent Harness SDK

[![Go Reference](https://pkg.go.dev/badge/github.com/hastekit/agent-sdk-go.svg)](https://pkg.go.dev/github.com/hastekit/agent-sdk-go)
[![Go Report Card](https://goreportcard.com/badge/github.com/hastekit/agent-sdk-go)](https://goreportcard.com/report/github.com/hastekit/agent-sdk-go)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)

A powerful Golang SDK for building AI agents and making LLM calls across multiple providers with a unified API. Switch between OpenAI, Anthropic, Gemini, and more with just a single line change.

## Features

- **🔄 Multi-Provider Support** - Unified API for OpenAI, Anthropic, Gemini, and more
- **🧅 Gateway Middleware** - Compose retries, provider fallback, and your own around every LLM call
- **🤖 Agent SDK** - Build sophisticated AI agents with tools, memory, and multi-step reasoning
- **👤 Human-in-the-Loop** - Integrate human feedback and approval workflows
- **🛡️ Durable Execution** - Create fault-tolerant agents with Restate or Temporal
- **🔧 Tool Calling** - Function calling and MCP (Model Context Protocol) tool integration
- **🧮 Code Mode** - Let the model call tools from a script it writes, and read only the result
- **🪝 Middlewares** - Intercept tool calls and model calls for auth, budgets, and audit
- **🏷️ Tool Annotations** - MCP-style behavioural hints on both MCP and function tools
- **⏰ Routines** - Persistent datetime/cron agent tasks with HTTP APIs and agent tools ([setup](pkg/routines/README.md))
- **💾 Conversation History** - Maintain context across interactions with built-in persistence
- **🧩 Sub-Agents & Handoffs** - Call a specialist as a tool, or transfer the conversation to it
- **🎚️ Steering** - Send a correction into a run already in flight
- **⚛️ React chat hooks** - Standalone headless chat state, conversation lists, and reconnecting streams ([package](packages/react/README.md))
- **🪁 CopilotKit integration** - Use CopilotKit as the UI for HasteKit agents, with server-side stop, reconnecting runs, interrupts and client tools ([package](packages/copilotkit/README.md))
- **🌊 Streaming Support** - Real-time streaming responses for better UX
- **🛑 Cancellation** - Stop in-flight runs cleanly, including mid-stream and mid-tool-call
- **📝 Structured Output** - JSON schema validation for reliable structured responses

## Table of Contents

- [Installation](#installation)
- [Quick Start](#quick-start)
- [Usage](#usage)
  - [LLM Client](#llm-client)
    - [Middleware](#middleware)
    - [Retries](#retries)
    - [Fallback](#fallback)
    - [Per-Model Middleware](#per-model-middleware)
  - [Agents](#agents)
    - [Sub-Agents](#sub-agents)
    - [Handoffs](#handoffs)
    - [Steering a Running Agent](#steering-a-running-agent)
  - [AG-UI](#ag-ui)
  - [Tools](#tools)
    - [Background Tool Execution](#background-tool-execution)
  - [Skills](#skills)
  - [Middlewares](#middlewares)
    - [Adding a Message to a Model Call](#adding-a-message-to-a-model-call)
    - [Middleware State](#middleware-state)
  - [Conversation History](#conversation-history)
  - [Durable Agents](#durable-agents)
- [Documentation](#documentation)
- [Examples](#examples)
- [License](#license)

## Installation

```bash
go get -u github.com/hastekit/agent-sdk-go
```

**Requirements:**
- Go 1.25.0 or higher

## Quick Start

### Simple Agent

```go
package main

import (
	"context"
	"fmt"
	hastekit "github.com/hastekit/agent-sdk-go"
	"log"
	"os"
)

func main() {
	client := hastekit.NewLLMClient([]hastekit.ProviderConfig{
		{
			ProviderName: hastekit.ProviderOpenAI,
			ApiKeys: []*hastekit.APIKeyConfig{
				{
					Name:   "Key 1",
					APIKey: os.Getenv("OPENAI_API_KEY"),
				},
			},
		},
	})

	model := client.Model("OpenAI/gpt-4.1-mini")

	agent, err := hastekit.NewAgent(&hastekit.AgentConfig{
		Name: "Assistant", LLM: model, Instruction: hastekit.NewPrompt("You are a helpful assistant."),
	})
	if err != nil {
		log.Fatal(err)
	}
	result, err := agent.Run(context.Background(), &hastekit.Input{
		Message: hastekit.UserTurn("Hello!"),
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Text())
}
```

Use `Run(ctx, *Input)` for a blocking result. Its context controls execution,
including cooperative cancellation of remote work. Use `Execute(ctx, *Input)`
for a detached execution with events:

```go
handle, err := agent.Execute(ctx, &hastekit.Input{
    Message: hastekit.UserTurn("Research this topic"),
})
if err != nil { return err }
for event := range handle.Chunks {
    // Render event.
    _ = event
}
result, err := handle.Wait(waitCtx)
// To stop execution: handle.Stop(ctx).
```

Canceling Execute's context disconnects its subscription; execution continues.
Canceling Wait's context stops only the wait. Local detached runs last only as
long as the process; use a durable runtime to survive process exit.

Handles buffer up to 256 pending events. If a consumer falls behind, Wait reports
`ErrStreamOverflow` alongside the execution result. Waiting without reading events
never blocks execution, but may report overflow; use Run when only the result is
needed. The legacy Result and Cancel methods remain aliases for Wait and Stop.

`Input` aliases `agents.AgentInput`: the same type supports ordinary messages,
attachments, sender attribution, and conversation identifiers. Optional `RunID`
selects the actual execution ID; omit it for generated IDs. Supplied IDs must be
unique within the namespace. AGUI passes its client's runId through to history
and stream events, so initial delivery and reconnects use the same identity.

Run-ID uniqueness is the persistence backend's responsibility. The SDK does not
read history to check for duplicates or add a creation flag to save metadata.
A database backend should enforce uniqueness when inserting new runs and handle
incremental saves as updates. The built-in memory and file stores retain their
append-on-save behavior for an existing run in the same thread.

### Migrating existing applications

- `NewAgent` now returns `(*Agent, error)` and validates configuration. Use
  `LLM` for the model provider and `Instruction` for the prompt provider.
  Use `NewPrompt("...")` for a static prompt.
- `NewFileHistory` and `OpenFileHistory` return `(*History, error)`. Call
  `Close()` once all agents sharing that history have stopped.
- HTTP routing uses an explicit registry. Create `NewRegistry()`, explicitly
  `Register(agent)`, and pass it to `NewHTTPHandler(registry)` or the AG-UI handler.
  Duplicate names in one registry return `ErrAgentAlreadyRegistered`.
- Each agent gets its own default memory broker. To share one, pass it explicitly
  through `WithRuntime(local_runtime.NewLocalRuntime(broker))`; the global `DefaultStreamBroker` was removed.
- Create durable agents with `NewAgent(config, WithRuntime(rt))`; their
  configurations register with that runtime instance. Replace
  `rt.Start()` with blocking `rt.Serve(ctx)` (Temporal) or
  `rt.Serve(ctx, listenAddress)` (Restate). Defer `rt.Close()`; the runtime closes
  its own client/server, while the caller owns supplied brokers and histories.
  `NewAgent` registers the configuration; `Serve` starts the worker.
- `MustNewAgent` and `MustNewFileHistory` explicitly panic on setup errors. Some
  shorter configuration examples below use `MustNewAgent`; prefer the checked
  constructors when handling application setup errors.

Custom implementations of `agents.Runtime` must expose `StreamBroker() agents.StreamBroker`
and `RegisterAgent(*agents.AgentOptions) error`. `NewAgent` calls `RegisterAgent`
with the validated, resolved configuration; runtimes without registration needs
can return nil. Registration errors are returned to the caller.

These constructor and registration changes are breaking API changes.

## Usage

### LLM Client

`hastekit.NewLLMClient` takes a list of provider configs and returns a client.
Bind a model with `client.Model("Provider/model")` — the returned value satisfies
the `llm.Provider` interface and exposes `NewResponses`,
`NewStreamingResponses`, and friends.

```go
// Single provider
client := hastekit.NewLLMClient([]hastekit.ProviderConfig{
    {
        ProviderName: hastekit.ProviderOpenAI,
        ApiKeys: []*hastekit.APIKeyConfig{
            {Name: "default", APIKey: os.Getenv("OPENAI_API_KEY")},
        },
    },
})

// Multiple providers — switch by changing the model string
client := hastekit.NewLLMClient([]hastekit.ProviderConfig{
    {
        ProviderName: hastekit.ProviderOpenAI,
        ApiKeys: []*hastekit.APIKeyConfig{
            {Name: "default", APIKey: os.Getenv("OPENAI_API_KEY")},
        },
    },
    {
        ProviderName: hastekit.ProviderAnthropic,
        ApiKeys: []*hastekit.APIKeyConfig{
            {Name: "default", APIKey: os.Getenv("ANTHROPIC_API_KEY")},
        },
    },
})

openai := client.Model("OpenAI/gpt-4o-mini")
claude := client.Model("Anthropic/claude-sonnet-4-5")
```

Provider constants: `hastekit.ProviderOpenAI`, `ProviderAnthropic`,
`ProviderGemini`, `ProviderXAI`, `ProviderBedrock`, `ProviderOllama`,
`ProviderOpenRouter`, `ProviderElevenLabs`, `ProviderSarvam`,
`ProviderDeepSeek`, `ProviderMoonshot` (Kimi models), `ProviderZAI` (GLM
models), `ProviderTypeSafe` (Jev decision models).

#### Decisions

A decision model answers typed questions about an input instead of writing
text: how likely a statement is (`predicate`), which of a set of values fits
(`choice`, with each value's probability), or where the input falls on a scale
(`score`). They are fast and cheap, which suits classifying, gating and model
routing. OpenAI (`OpenAI/gpt-6-luna`, the Decisions API) and TypeSafe
(`TypeSafe/jev-latest`) serve them; other providers return
`base.ErrDecisionsUnsupported`.

```go
resp, err := client.Model("OpenAI/gpt-6-luna").NewDecision(ctx, &decisions.Request{
    Input: responses.InputUnion{OfInputMessageList: history}, // or OfString
    Questions: []decisions.Question{
        decisions.Predicate("needs_tools", "The assistant must call more tools to finish."),
        decisions.ChoiceOf("tier", "Which model tier should handle the next step?",
            decisions.Choice{Value: "fast", Description: "simple, single-step work"},
            decisions.Choice{Value: "strong", Description: "multi-step planning"}),
        decisions.ScoreOf("difficulty", "How hard is the task?",
            decisions.Level{Label: "trivial"}, decisions.Level{Label: "moderate"}, decisions.Level{Label: "hard"}),
    },
})
tier, _ := resp.Answer("tier") // tier.Choice, tier.ChoiceProbabilities, tier.Confidence
```

Answers come back in question order. An answer of type `refusal` means the
model declined that question; the others still stand. A conversation is sent to
OpenAI as its messages, tool calls and tool results; TypeSafe gets it as a JSON
list of the same. Image input is not supported for TypeSafe yet.

#### Middleware

Every call a client makes runs through a middleware chain. Nothing is
installed unless you ask for it — a call that fails is otherwise reported as
it happened — except tracing, which every client adds innermost so each
attempt gets its own span.

```go
import "github.com/hastekit/agent-sdk-go/pkg/gateway/middleware"

client := hastekit.NewLLMClient(configs, hastekit.WithMiddleware(
    middleware.NewFallbackModels("Anthropic/claude-sonnet-4-5"),
    middleware.NewRetry(middleware.RetryConfig{}),
))
```

The chain is written outermost first, and the order is yours to choose.
Fallback belongs outside retry: that way a provider is retried on its own
before the chain gives up on it, where the other way round a 503 that would
have cleared on the second attempt costs you a switch to a different model
instead.

Anything satisfying `gateway.Middleware` goes in the same list, so a budget
check, a cache, or a request log sits alongside the built-in ones:

```go
type auditLog struct{}

func (auditLog) HandleRequest(next gateway.RequestHandler) gateway.RequestHandler {
    return func(ctx context.Context, p llm.ProviderName, key string, r *llm.Request) (*llm.Response, error) {
        resp, err := next(ctx, p, key, r)
        record(p, r.GetRequestedModel(), err)
        return resp, err
    }
}

func (auditLog) HandleStreamingRequest(next gateway.StreamingRequestHandler) gateway.StreamingRequestHandler {
    return next
}

client := hastekit.NewLLMClient(configs, hastekit.WithMiddleware(auditLog{}, middleware.NewRetry(middleware.RetryConfig{})))
```

Middleware that needs the provider configuration — fallback, which resolves a
key for a provider the caller never named — is handed it when the chain is
installed, so you never pass a config store yourself.

#### Retries

`middleware.NewRetry` re-issues a call that failed for a reason another
attempt could plausibly fix. The zero `RetryConfig` is a usable policy: three
attempts, 500ms initial backoff doubling to a 30s ceiling, jittered. A
provider that names its own delay in a `Retry-After` header is obeyed as given
rather than jittered — it knows when its limit resets.

```go
middleware.NewRetry(middleware.RetryConfig{
    MaxAttempts:    5,               // counts the first call
    InitialBackoff: time.Second,
    MaxBackoff:     time.Minute,
})
```

Retried: 408, 409, 425, 429, and 500/502/503/504, plus transport failures —
timeouts, connection resets, truncated bodies. Not retried: a cancelled
context, and every 4xx that describes the request itself, since the same
request fails the same way on the next attempt.

Streaming is retried only up to the first chunk the caller sees. A stream that
fails before delivering anything is indistinguishable from one that never
opened, so it is retried transparently; once a chunk has been forwarded the
attempt is committed, because there is no way to un-send it and no provider
supports resuming a stream from the middle.

#### Fallback

`middleware.NewFallbackModels` sends a call to a different provider when the
one you asked for fails. Each target is tried in order, and — where retry sits
inside it — each target gets its own full retry budget before the chain moves
on.

```go
middleware.NewFallbackModels("Anthropic/claude-sonnet-4-5", "Gemini/gemini-2.5-flash")

// Or built explicitly, when you want to set the policy too.
middleware.NewFallback(middleware.FallbackConfig{
    Targets:      middleware.FallbackModels("Anthropic/claude-sonnet-4-5"),
    Fallbackable: func(err error) bool { return llm.StatusCodeOf(err) == 429 },
})
```

Each target's API key is resolved from the configs the client was built with,
so every target needs one; a target without a key is skipped rather than
failing the call. An id naming only a provider — `"OpenRouter"` — keeps the
model the caller asked for and only redirects the provider, which is what a
target on an OpenAI-compatible mirror wants.

Fallback moves on for almost any failure — a rate limit, an outage, an expired
key, a retired model. The exceptions are a cancelled context and the two
statuses that describe the request itself (400 and 422), since a request one
provider could not parse will not parse anywhere else.

> Streaming follows the same commit rule as retrying: a stream that fails
> before delivering a chunk can move to the next target, but one that has
> already delivered anything cannot — half an answer from one model finished
> by another is worse than a clean failure.

#### Per-Model Middleware

`WithMiddleware` on `Model` replaces the client's chain for that one model.
There is no merging: a chain is an ordered whole, and picking entries out of
one by type would not survive middleware you wrote yourself.

```go
client := hastekit.NewLLMClient(configs, hastekit.WithMiddleware(
    middleware.NewRetry(middleware.RetryConfig{}),
))

// Inherits the client's chain.
fast := client.Model("OpenAI/gpt-4o-mini")

// Tries harder, and falls back.
critical := client.Model("OpenAI/gpt-4o", hastekit.WithMiddleware(
    middleware.NewFallbackModels("Anthropic/claude-opus-4-5", "Gemini/gemini-2.5-pro"),
    middleware.NewRetry(middleware.RetryConfig{MaxAttempts: 5}),
))

// An LLM judge, held to exactly what the provider did on the first attempt.
judge := client.Model("OpenAI/gpt-4o", hastekit.WithoutMiddleware())
```

A model naming its own chain builds one, so bind a model once at setup rather
than per request.

### Agents

#### Agent with Custom Tools

`hastekit.NewTool` turns any `func(ctx, In) (Out, error)` into a tool. The input
JSON schema is derived from the argument struct, and arguments/results are
marshalled for you:

```go
type WeatherArgs struct {
    Location string `json:"location" jsonschema_description:"City name"`
}

type Weather struct {
    TempC     float64 `json:"temp_c"`
    Condition string  `json:"condition"`
}

func getWeather(ctx context.Context, args WeatherArgs) (Weather, error) {
    // Your logic here
    return Weather{TempC: 22.5, Condition: "Sunny"}, nil
}

weatherTool := hastekit.NewTool(getWeather,
    hastekit.WithName("get_weather"), // optional; defaults to the function name
    hastekit.WithDescription("Get current weather for a location"),
    hastekit.WithReadOnly(true), // optional behavioural hint
)

// Use the tool
agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name:        "Weather Assistant",
    Instruction: hastekit.NewPrompt("You help users check the weather."),
    LLM:         client.Model("OpenAI/gpt-4o-mini"),
    Tools:       []hastekit.Tool{weatherTool},
})
```

Tools that implement the `agents.Tool` interface directly also work and can be
mixed into the same `Tools` slice. The interface is two methods — `Execute`, and
`GetToolDescriptor() *agents.BaseTool` for the tool's schema, name and flags —
and embedding `agents.BaseTool` supplies the second one, so a hand-written tool
only defines `Execute`:

```go
type DeleteUserTool struct {
    *agents.BaseTool
}

func NewDeleteUserTool() *DeleteUserTool {
    return &DeleteUserTool{
        BaseTool: &agents.BaseTool{
            RequiresApproval: true,
            ToolUnion: responses.ToolUnion{
                OfFunction: &responses.FunctionTool{
                    Name:        "delete_user",
                    Description: utils.Ptr("Permanently deletes a user account"),
                    Parameters: map[string]any{
                        "type":       "object",
                        "properties": map[string]any{"user_id": map[string]any{"type": "string"}},
                        "required":   []string{"user_id"},
                    },
                },
            },
        },
    }
}

func (t *DeleteUserTool) Execute(ctx context.Context, params *agents.ToolCall) (*agents.ToolCallResponse, error) {
    // Your logic here
}
```

#### Sub-Agents

An agent can be given to another agent as a tool, so a specialist is called the
same way a function is — the caller stays in charge and gets the sub-agent's
answer back as a tool result:

```go
import "github.com/hastekit/agent-sdk-go/pkg/agents/tools"

researcher := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name:        "Researcher",
    Instruction: hastekit.NewPrompt("You research topics thoroughly."),
    LLM:         model,
})

agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name:        "Assistant",
    Instruction: hastekit.NewPrompt("You are a helpful assistant."),
    LLM:         model,
    Tools: []agents.Tool{
        tools.NewAgentTool(
            "research",
            "Research a topic in depth",
            researcher,
            tools.SubAgentContextModeNone,
        ),
    },
})
```

The context mode decides who keeps track of the sub-agent's conversation. Under
`SubAgentContextModeNone` the calling model does: `thread_id` is one of the tool's
parameters, and the thread the sub-agent ran on comes back in the result for it to
pass in next time. Under `SubAgentContextModeIsolated` the tool does, holding the
thread in the call's own state, so the sub-agent remembers its earlier turns
without the model having to carry an id around.

A sub-agent that pauses for approval pauses the whole run, however deeply it is
nested, and resuming resumes it in place rather than starting it again.

#### Handoffs

A handoff transfers the conversation instead of borrowing an answer: the target
agent takes over the thread and replies to the user directly.

```go
agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name:        "Triage",
    Instruction: hastekit.NewPrompt("Route the user to the right specialist."),
    LLM:         model,
    Handoffs: []*agents.Handoff{
        agents.NewHandoff("Billing", "Questions about invoices and payments", billingAgent),
        agents.NewHandoff("Support", "Technical troubleshooting", supportAgent),
    },
})
```

The model picks a target by calling the generated `transfer_to_agent` tool.

By default the next turn starts at the root agent again. Set `StickyHandoff: true`
on the agent to keep the thread with whichever specialist last handled it, so a
user mid-conversation with Billing is not re-triaged on every message — a later
handoff moves the thread on, and a handoff back to the root unsticks it.

#### Streaming Chunks and Cancellation

`agent.Execute` returns a handle. Range over `handle.Chunks` to forward live deltas (UI, SSE, logs); call `handle.Stop(ctx)` to stop the run — it records a "Cancelled by user" assistant turn in history and emits `run.completed` cleanly.

`Stop` does not wait for an iteration boundary. It reaches work already in flight:

- **Mid-stream** — the model call is cut off where it is, rather than waited out. Text that had already streamed still reached the client, but the turn is recorded as cancelled rather than as a half-answer the model never finished.
- **Mid-tool-call** — a running tool has its context cancelled; a tool that ignores cancellation is abandoned after a grace period so the run still ends.

Either way the loop's invariant holds: every `function_call` in history is answered, so a stopped thread is still a valid thread to resume from.

```go
handle, err := agent.Execute(ctx, &agents.AgentInput{
    Message: history.Message{
        Messages: []responses.InputMessageUnion{
            responses.UserMessage("Walk me through how to set up Postgres replication."),
        },
    },
})
if err != nil { log.Fatal(err) }

// Cancel after 5 seconds — the agent finishes its current step and stops gracefully.
go func() {
    time.Sleep(5 * time.Second)
    _ = handle.Stop(context.Background())
}()

for chunk := range handle.Chunks {
    if chunk.OfOutputTextDelta != nil {
        fmt.Print(chunk.OfOutputTextDelta.Delta)
    }
}

out, err := handle.Wait()
```

Provider streams now report terminal failures through `ResponseChunk.OfError`. Agent handles return those failures as errors; a stream that ends without `response.completed` also fails instead of returning a partial answer. Custom providers must emit a completion event on success.

The OpenAI, Anthropic, and Gemini clients attach the caller's context to HTTP requests and accept an optional `ClientOptions.HTTPClient` for custom timeouts and transports. Cancelling the request context stops both the HTTP request and blocked stream sends.

The `StreamID` on the handle (also returned in the `X-Stream-Id` HTTP header when serving over HTTP) lets you re-subscribe to the same broker channel — useful for resuming a stream after a page refresh, or for stopping the run from a different process.

#### Steering a Running Agent

A run does not have to be left alone until it finishes. The same broker that
carries a stop can carry a message into a run already in flight — the loop drains
the queue at iteration boundaries, the same cadence at which it checks for a stop,
and once more when the model has finished answering, and folds what it finds into
the conversation before the next model call:

```go
err := broker.EnqueueMessage(ctx, streamID, history.Message{
    Messages: []responses.InputMessageUnion{
        responses.UserMessage("Actually, focus on the last quarter only."),
    },
})
```

The agent finishes the tool calls already running, then continues with the new
instruction in context, so a correction lands without losing the work so far. A
message that arrives during what would have been the final reply gets an answer of
its own in the same run. A stop discards whatever is still queued, and a message
is left unanswered if the run has used up `MaxLoops` or is a `SingleTurn` agent, or
arrives after that last check, as the run is finishing. Clients should treat a
message as delivered only once the run announces taking it in.

#### Turn context

`AgentInput.Context` is what a turn tells the model about where it was sent
from: the page on screen, the selected text, the channel being edited.

```go
handle, err := agent.Execute(ctx, &agents.AgentInput{
    ThreadID: "thread", Principal: who,
    Message:  hastekit.UserTurn("Fill the gaps."),
    Context: []agents.ContextItem{
        {Description: "channelId", Value: "ch-1"},
        {Description: "page", Value: "/schedule"},
    },
})
```

The agent renders it as a `<context>` block on the turn's user message, one
`description: value` line each, so every caller gets the same block: an AG-UI
request, a scheduled job, your own code. The block is saved with the message;
AG-UI strips it when it reads a thread back for a client.

The run's tool calls carry it as `call.Context`, and templates read an item by
its description: `{{Context.channelId}}` in a prompt
(`prompts.ResolveTemplate`) or in per-call MCP metadata.

A sub-agent gets its caller's turn context as its own: its model reads the
block on its message and its tool calls carry it. A run a background result
wakes carries the context of the turn that started the task, for its tool
calls; the result's notice is not given the block again, since the thread's
model already read it.

### AG-UI

Agents are served to the browser over the [AG-UI protocol](https://github.com/ag-ui-protocol/ag-ui) — the standard event-stream protocol that frontend agent frameworks (CopilotKit, raw `@ag-ui/client`, etc.) speak. The `pkg/agui` package translates the SDK's streaming chunks into canonical AG-UI events (text messages, reasoning, tool calls, steps, human-in-the-loop interrupts) over SSE:

```go
import "github.com/hastekit/agent-sdk-go/pkg/agui"

// Construct an agent, then register it explicitly.
agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name: "Assistant",
    // ...
})

registry := hastekit.NewRegistry()
if err := registry.Register(agent); err != nil { log.Fatal(err) }

// Exposes:
//   GET  /agents                                   → registered agent names
//   POST /agents/{agent}/run                       → AG-UI run endpoint (SSE)
//   GET  /agents/{agent}/threads/{thread}/stream   → rejoin the run in flight (SSE)
//   GET  /agents/{agent}/threads/{thread}/tasks/{task}/stream → a background task's progress (SSE)
//   GET  /agents/{agent}/runs                      → long poll: runs in the resolved namespace
//   GET  /agents/{agent}/threads                   → stored conversation threads, newest first
//   GET  /agents/{agent}/threads/{thread}/messages → thread history as AG-UI messages
http.ListenAndServe(":8080", agui.NewHandler(agents.StaticRegistry(registry)))

// Or mount a single agent's run endpoint on an existing mux:
// mux.Handle("POST /assistant/run", agui.AgentHandler(agent))
```

For a zero-setup browser chat UI, the `pkg/agui/web` package embeds a ready-made [CopilotKit](https://copilotkit.ai) chat into your binary with `go:embed` — no Node toolchain or separate frontend deploy needed to *run* it:

```go
import "github.com/hastekit/agent-sdk-go/pkg/agui/web"

// Serves the embedded CopilotKit chat UI at / and the AG-UI protocol
// endpoints under /api/agui/*.
if err := web.Serve(":8080", agents.StaticRegistry(registry)); err != nil {
    log.Fatal(err)
}
```

Registered agents are also accessible through A2A 1.0 JSON-RPC:

- `GET /api/agui/a2a/` lists agents and their discovery URLs.
- `GET /api/agui/a2a/{agent}/.well-known/agent-card.json` returns an agent card.
- `POST /api/agui/a2a/{agent}` accepts A2A requests, including streaming,
  task lookup/listing, cancellation, and continuation after an input-required pause.

See [A2A setup and protocol examples](pkg/agui/A2A.md). The adapter supports text
and JSON data; task state is isolated per agent and resolved namespace and is
in memory by default. Configure shared A2A persistence/queues for multiple replicas.

An agent can also call an agent that runs elsewhere over A2A, as a sub-agent:
`agents.NewRemoteAgentTool` gives it a tool that sends the remote agent a message
and returns its answer, and `agents.NewAsyncRemoteAgentTool` one that leaves the
remote agent working in the background and can steer it meanwhile.
`hastekit.NewRemoteAgentProxy` builds an agent of this process that stands in
for the remote one, to register and call as any agent built here. See
[Calling a remote agent as a sub-agent](pkg/agui/A2A.md#calling-a-remote-agent-as-a-sub-agent)
and [`examples/agents/17_a2a_remote_sub_agent`](examples/agents/17_a2a_remote_sub_agent).

The embedded UI lists registered agents, shows a sidebar of prior conversations (select one to resume it on the same thread), streams assistant text, reasoning, and tool calls live, and renders CopilotKit's `useInterrupt` approval cards inline when a run pauses for human-in-the-loop tool approval.

The messages endpoint is paginated:

```text
GET /agents/{agent}/threads/{thread}/messages?limit=50
GET /agents/{agent}/threads/{thread}/messages?limit=50&cursor=<nextCursor>
```

The default page contains the latest 50 stored turns (`limit`: 1–200). A turn
can contain several AG-UI messages; paging preserves complete turns rather than
splitting their tool calls and results. Messages within each page are chronological.
The response includes `nextCursor` and `hasMore`; prepend each older page to the
messages already loaded. Invalid, expired, or wrong-namespace/thread cursors
return 400. The `run` field always reflects the latest stored turn, including
when requesting older messages.

The embedded chat loads older pages when scrolling up, with a load/retry button.
Full-history mode fetches all pages to retain its existing behavior. SSE replay cursors remain separate from history cursors.

For efficient database queries, implement `history.TranscriptPageReader`.
`TranscriptPageOptions.BeforeRunID` is an exclusive boundary in insertion order,
not lexical run-ID order. Return chronological `Rows`, `NextBeforeRunID` when
older rows remain, and `Latest` for current thread state. The built-in memory/file
stores support this interface. Legacy adapters remain compatible through a
full-transcript fallback, which bounds the HTTP response but not storage reads.

Conversation listing works when the agent's persistence adapter implements `history.ThreadLister` — the SDK's built-in in-memory and file adapters both do. For adapters that can't enumerate threads, the listing endpoint answers `501` and the UI hides the picker.

The CopilotKit UI is a Vite/React app under [`pkg/agui/web/ui`](pkg/agui/web/ui); its build output is committed to `pkg/agui/web/static`, so `go build` never needs Node. Rebuild only when changing the UI source (`cd pkg/agui/web/ui && pnpm install && pnpm build`). CopilotKit v2 can't be loaded from a public ESM CDN (its dependency graph breaks esm.sh/jsDelivr), so it's bundled. To keep the embedded weight down to ~1MB (from ~17MB), the build aliases out CopilotKit's heaviest optional dependencies — the markdown renderer's Shiki/Mermaid/Cytoscape stack (swapped for a lightweight `react-markdown` shim), KaTeX's math fonts, and the dev-console web-inspector — none of which the chat needs.

Options (shared by `agui.NewHandler`, `agui.AgentHandler`, `web.Handler`, and `web.Serve`):

```go
web.Serve(":8080", client,
    agui.WithPrincipalResolver(func(r *http.Request) (agents.Principal, error) {
        // Resolve from identity supplied by your authentication middleware.
        return agents.Principal{ID: "ada@acme.io", Namespace: "acme-ada"}, nil
    }),
    agui.WithSenderID("guest"),     // the sender of turns whose principal has no ID (default "user")
    agui.WithContextResolver(func(r *http.Request, threadID string, items []agents.ContextItem) ([]agents.ContextItem, error) {
        return append(items, agents.ContextItem{Description: "plan", Value: planOf(r)}), nil
    }),                             // the turn context, settled on the server
    agui.WithFullHistory(),         // forward the client's full message list
                                    // (only for agents without persistence)
    agui.WithKeepalive(10*time.Second), // SSE keep-alive interval (default 15s)
)
```

Every per-caller value is resolved per request, so one handler serves every
user: there is no need to build a handler per namespace. Features left
unconfigured (attachments, connectors) answer 501 with why.

The principal resolver runs once per API request after route matching, so
request context and `PathValue` are available. Its principal's `Namespace` is
used for runs, history, thread listing, stream rejoining, attachments,
connectors, routines, agent configs and the default run-feed scope. A nil
resolver or an empty/whitespace-only namespace uses `"default"`. Resolver
errors return HTTP 403 without exposing the error text or falling back to
another namespace. (`WithNamespace`, and later `WithNamespaceResolver`, were
replaced by it.)

The embedded UI has no namespace selector and sends no namespace overrides,
including on run-feed requests. With no resolver configured, it uses `"default"`
for every endpoint. A configured resolver can still derive identity from the
same-origin session on the server.

Run feeds always use the resolved namespace. The old `?namespaces=` parameter
is rejected with HTTP 400; additional namespace selection is not supported.

Stop requests now require `threadId` in the JSON body or query. The server derives
the stream ID from that thread and the resolved namespace. An optional `streamId`
must match or the request returns HTTP 403. Raw stream-ID-only requests return
HTTP 400. This is a breaking change for custom stop clients; the embedded UI has
been updated.

```http
POST /agents/Assistant/stop
Content-Type: application/json

{"threadId":"conversation-123"}
```

Rejoining streams supports SSE resume cursors. Each initial and replayed event
has an opaque `id:`. After a connection drops, send the last **complete** event
ID to receive only the events after it:

```http
GET /agents/Assistant/threads/conversation-123/stream
Last-Event-ID: <last-received-event-id>
```

For clients that cannot set headers, `?lastEventId=<URL-encoded-event-id>` is
also supported. Supplying conflicting header/query values returns HTTP 400.
Without either value, the endpoint replays all retained events for the latest
run on that thread. This also works after the run finishes. Older conversation
history is available through the thread's `/messages` endpoint; stream replay
is bounded by the broker's retention window.

Cursors are scoped to the resolved namespace, thread, and run. Malformed or
wrong-stream cursors return HTTP 400. An expired, trimmed, replaced, or unknown
event cursor returns HTTP 410 instead of silently skipping data: reload thread
history and reconnect without a cursor. Custom brokers must implement
`agents.StreamReplayReader` to support cursor validation and completed replay;
the built-in memory and Redis brokers implement it. Unsupported cursor requests
return HTTP 501. A thread with neither a live run nor retained events returns 204.

The embedded UI reconnects after network errors, premature EOF, or a 45-second
idle timeout. It retains the last complete event ID only within the current
stream subscription and reconnects using GET, never repeating the POST that
started the run. A full page reload sends no cursor. Expired replay is surfaced
as an error so the user can reload history.

Every run ends with `RUN_FINISHED` carrying an AG-UI 1.0 `outcome`:

- A run waiting on a person (a tool approval, or a form or URL elicitation) ends with `{"type": "interrupt", "interrupts": [...]}`. Each interrupt's `id` is the paused tool call's id; approvals have `reason: "tool_call"` and expect `{"approved": boolean}`, elicitations have `reason: "input_required"` with the form's schema as `responseSchema`. The client answers every open interrupt on the next POST with `resume: [{"interruptId", "status": "resolved" | "cancelled", "payload"}]`; CopilotKit's `useInterrupt` does this for you.
- A run that left client tool calls ends with `{"type": "success"}` and those calls unanswered in the stream; the client answers them with tool messages (see Client tools). The outcome does not name them (`pendingToolCallIds`), because clients before AG-UI 1.0, including current CopilotKit releases, reject that field; 1.0 clients treat calls with no result as pending.
- Otherwise `{"type": "success"}`. Token usage is reported in the top-level `usage` list.

The outcome is the only pause signal: pauses do not replace the client's agent state with a `STATE_SNAPSHOT`, and there is no `on_interrupt` `CUSTOM` event. Answers come only from `resume`; the pre-1.0 `forwardedProps.command.resume.decisions[]` form is not read.

#### Client tools

Tools a browser runs itself (CopilotKit's `useFrontendTool`, or `clientTools` in
`@hastekit/react`) arrive with each run in `RunAgentInput.tools`. The model can
call them like any other tool; server-side tools win name collisions. The client
runs a call to one of its own tools as soon as the call has streamed in and
sends the result as an ordinary tool message to `POST /agents/{agent}/run`. The
run waits for it, 30 seconds by default, and carries on without a second
request. If the result has not arrived by then, the run pauses on the call with
a client_tool interrupt, and the tool message resumes it — which is what stock
AG-UI clients such as CopilotKit send, after the run has ended. Client tools
need no configuration; `AgentConfig.ClientTools` only changes the wait.

Inside the agent the two cases stay apart: a waiting call takes the client's
tool output through the stream broker, and a paused call is resumed like any
other interrupt, by a resolution approving it with the result as its
`Content`. The AG-UI handler turns a tool message answering a paused client
tool into that resolution once it has claimed the thread, so a result sent
just as the run pauses still resumes it. A caller driving `Agent.Execute`
directly resumes a paused client tool the same way it answers an approval; a
tool output in a run's input is kept only alongside the call it answers (a
full-history replay), and dropped otherwise.

The server knows a client's tools only from the request that starts a run, so a
client sends them with every request, including tool results and resumes, as
CopilotKit and both HasteKit packages do. A run the server starts itself, when a
background task's result arrives on an idle thread, offers the tools of the run
that started the task. A paused client tool call is still resolved by a request
that omits them, but the rest of that run cannot call them.


```go
hastekit.AgentConfig{
    // Wait up to two minutes. A negative timeout pauses at once, for clients
    // that only answer after the run has paused.
    ClientTools: agents.ClientToolOptions{Timeout: 2 * time.Minute},
}
```

A tool message that reaches a live run is not queued like other turns: the
stream broker keeps it for its call, where the waiting tool reads it
(`StreamBroker.WaitToolResult`). The built-in memory and Redis brokers do this (Redis for multiple
replicas). Results are scoped to the thread's stream, which is derived from the
namespace, and the first result for a call wins. A tool message for nothing the thread is waiting on,
such as a result that arrives after its run moved on, is acknowledged (204)
without starting a run. A turn sent just as a run ends waits for the run to
release the thread and starts the next one, rather than joining the run that is
finishing. Under Temporal the wait runs as a heartbeating activity; under
Restate it runs in a journaled step, so set the Restate invocation timeouts
above the client tool timeout. The embedded UI ships one browser tool, `get_browser_context` (time zone, locale, local time).

#### Context usage

After each model call the run reports the current context size as a
`hastekit.context_usage` CUSTOM event: `{tokens, agentName}`. `tokens`
is what the next prompt starts from (the call's measured prompt and reply).
The thread messages endpoint returns the last figure as `context`, for a page
that has just loaded. The embedded UI shows the token count under the composer,
for example `9.1k tokens in context`.

#### CopilotKit

[`@hastekit/copilotkit`](packages/copilotkit/README.md) connects a CopilotKit
app to these endpoints. Register a `HastekitAgent` with `CopilotKitProvider`,
and the package's hooks handle interrupts and client tools; the embedded UI is
built on it.

### Tools

#### MCP Tools Integration

An `mcpclient.Client` gives an agent its MCP servers, read from one store:
`NewInlineStore` for servers written in code, or `NewFileStore` for one JSON
config file:

```go
client := mcpclient.NewClient(mcpclient.NewInlineStore(mcpclient.ServerConfig{
    Name: "sample", Endpoint: "http://localhost:9001/sse", Transport: mcpclient.TransportSSE,
    ToolPrefix: "sample__",
    ToolFilter: mcpclient.ToolFilter{Include: []string{"list_users", "get_user"}},
    Headers: map[string]string{"X-Tenant": "{{Principal.Attributes.tenant}}", "X-User": "{{Principal.ID}}"},
    Meta: map[string]any{"thread_id": "{{Thread.ID}}", "run_id": "{{run_id}}"},
}))

agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name: "MCP Agent", LLM: model,
    Instruction: hastekit.NewPrompt("You are a helpful assistant."),
    MCPClient: client,
})
```

`NewFileStore(path)` reads `{"servers": [ ... ]}` from one file on every
listing, so an edit appears on the next run. Both stores serve the same
servers to every namespace. A store receives the run's principal, so a host's own
`mcpclient.Store`, such as one over a database, can add servers for one
namespace; those are held to user rules, and the host serves its own routes to
manage them.

#### The principal: what a connection may depend on

A run's `AgentInput.Principal` is all that a connection to something outside
the agent sees: an MCP server's `Headers` and `Env` templates, a
`CredentialProvider`, an `mcpclient.Store` and a `skills.Store` each take the
`agents.Principal`. Neither the run context nor the thread is part of it: a
connection belongs to who it is for, not to a conversation. A principal is
therefore enough to start or resume a run that reaches every connector, which
is what a sub-agent, a background wake and a scheduled run have.

Header and env templates read these keys (`agents.PrincipalTemplateData`).
One that is not set resolves to the empty string; a template naming anything
else, `{{Thread.ID}}` included, fails the connection:

| Template | Value |
| --- | --- |
| `{{Principal.ID}}` | who the run acts for |
| `{{Principal.Attributes.<key>}}` | one of your facts about them |
| `{{Namespace}}`, `{{Principal.Namespace}}` | the run's storage partition |

Put what a connector needs to know about the caller on the principal, in your
`PrincipalResolver`. Attribute keys are yours to name; one a template reads
must be a plain identifier (`tenant`, `account_id`). An attribute the principal
does not carry reads as empty, so a misspelled one is not caught: check it
where you build the principal.

`client.Only(servers)` gives an agent only the named servers, each narrowed to
the tools it names, such as
`client.Only(map[string]mcpclient.ToolFilter{"docs": {}, "github": {Include:
[]string{"get_issue"}}})`. The narrowed client shares the client's connections
and caches. `AgentInput.MCP` lets a run disable or narrow any server except one
marked `AlwaysOn`. Servers are taken in the store's order; on a tool-name
clash, the earlier keeps the name. Discovery returns tools and connector
statuses for the prompt.

See [MCP configuration stores](pkg/agents/mcpclient/CATALOG.md) for the store
contract, selection, caching, and connector management APIs.

- `ToolFilter` accepts Include/Exclude lists of original server tool names. An empty
  Include allows all tools; Exclude wins.
- `DeferredTools: &mcpclient.ToolFilter{Exclude: []string{"search"}}` defers all
  exposed tools except `search`. A nil DeferredTools leaves every tool available.
- `ToolPrefix: "fs__"` exposes `read_file` as `fs__read_file`; filters and approval
  lists still use original tool names.
- `CacheTTLSeconds` and `DefaultCacheScope` configure discovery caching. Supply a
  cache with the `mcpclient.WithSchemaCache(cache)` client option. Use public scope only when all users
  see the same tools; private is the default when the server omits its scope.

#### Per-call MCP metadata

`ServerConfig.Meta` supports nested `{{key}}` string templates resolved
immediately before execution, from `ToolCall.TemplateData()`: the principal
keys above, the call's thread as `{{Thread.ID}}` and
`{{Thread.ConversationID}}`, the turn's context as `{{Context.x}}`, the request's
`{{ForwardedProps.x}}` and the app's `{{AppState.x}}`. Use it for what belongs to one call of one
turn, such as a run ID, instead of headers: metadata does not affect connection
or schema cache keys. The MCP server reads `req.Params.Meta`. Resolution
happens inside Temporal activities or Restate steps, so retries use the
persisted call. A template naming a value the call does not have resolves to
the empty string.

#### MCP servers over stdio

Developer-owned configs can start an MCP process on demand:

```go
client := mcpclient.NewClient(mcpclient.NewInlineStore(mcpclient.ServerConfig{
    Name: "filesystem", Transport: mcpclient.TransportStdio,
    Command: []string{"npx", "-y", "@modelcontextprotocol/server-filesystem", "/tmp"},
    Env: map[string]string{"TENANT": "{{Principal.Attributes.tenant}}"},
    ToolPrefix: "fs__",
}))
```

The child process inherits the host environment plus configured values. Filters,
approvals, deferral, prefixes, and caching work across transports.

#### User connectors and OAuth

`mcpclient.NewHandler(client, ...)` lists the requester's connectors and
connects their accounts to OAuth servers; it never writes. Pass the agents'
whole client, not one narrowed with `Only`. `ServerConfig.Authorization`
contains OAuth application settings. A shared `OAuthCredentialProvider` resolves
and refreshes tokens stored by **namespace + `OAuthCredentialKey`** (owner,
server name, and OAuth client), without a separate server registry.

```go
// gmail is a ServerConfig with Authorization set; see OAUTH.md.
client := mcpclient.NewClient(mcpclient.NewInlineStore(gmail), mcpclient.WithCredentials(provider))
handler := web.Handler(registry,
    agui.WithPrincipalResolver(authenticatedPrincipal),
    agui.WithMCPClient(client, mcpclient.WithOAuth(provider)),
)
```

The web routes live under `/api/agui/mcp`; OAuth connect/callback routes read settings
from the client's definitions even before the first agent run. A server that publishes its
authorization metadata needs only its URL and the callback: connecting discovers
its authorization server and registers a client there (dynamic client
registration), using the MCP Go SDK's metadata functions, then authorizes
through the same PKCE flow as any other server, and keeps the registration in
the credential store. See [persisted MCP credentials, discovery
and Gmail setup](pkg/agents/mcpclient/OAUTH.md) and `samples/new/main.go`.

A server given to `NewInlineStore` can instead carry a `CredentialsProvider` of its own,
as each of the MCP Go SDK's transports takes its own OAuth handler; file and
namespace definitions cannot. Write one for a server whose tokens come from
somewhere the client's provider knows nothing about, such as a token service of
the host's own. Servers with their own providers, OAuth, static-header and open
servers mix in one client; see [a server's own credentials
provider](pkg/agents/mcpclient/OAUTH.md#a-servers-own-credentials-provider).

#### Tool Annotations

Tools can advertise what they do. The hints mirror [MCP's tool annotations](https://modelcontextprotocol.io/docs/concepts/tools), so hints read off an MCP server and hints declared on a local function tool are the same thing — one policy can read both:

```go
readTool := hastekit.NewTool(listUsers,
    hastekit.WithName("list_users"),
    hastekit.WithTitle("List users"), // human-readable, for UI
    hastekit.WithReadOnly(true),
)

writeTool := hastekit.NewTool(deleteUser,
    hastekit.WithName("delete_user"),
    hastekit.WithDestructive(true),
    hastekit.WithIdempotent(false),
    hastekit.WithOpenWorld(false),
)
```

MCP tools carry whatever their server declared; nothing extra is needed to pick them up. Read the hints back off the tool's descriptor:

```go
if tool.GetToolDescriptor().Annotations.IsDestructive() {
    // gate it — see Middlewares below
}
```

A tool call middleware is handed the same descriptor, which is where a policy usually reads them.

Every hint is a pointer, so "nothing was said" stays distinguishable from "false was said". Prefer the `Is*` helpers over reading fields directly: they are nil-safe and apply MCP's defaults, which are deliberately conservative — an unset `DestructiveHint` reads as destructive, an unset `ReadOnlyHint` as not read-only.

> Hints are self-reported: they describe intent, not enforcement. Never let a hint from an untrusted MCP server widen what a tool is allowed to do.

#### Code mode

Code mode, or programmatic tool calling, has the model write a script that calls tools, rather than call them one at a time. One model turn can then loop over, filter and combine many calls, and the model reads only what the script returns: the results along the way never enter the conversation.

```go
agent, err := hastekit.NewAgent(&hastekit.AgentConfig{
    Name: "analyst", LLM: model,
    Tools:    []hastekit.Tool{listCustomers, listOrders},
    CodeMode: &hastekit.CodeModeOptions{},
})
```

The model is offered a `run_code` tool that declares the others in TypeScript, and calls it with JavaScript such as:

```js
const customers = await tools.list_customers({});
const orders = await Promise.all(customers.map(c => tools.list_orders({ customer_id: c.id })));
return orders.flat().filter(o => o.total > 100).length;
```

The agent's own `Tools` and its MCP tools move into the script, and the model no longer calls them directly. Tools that need approval, background tools, handoffs, skills, client tools and provider tools stay direct. A deferred tool can be called both ways once `ToolSearch` has activated it. `Include` keeps more tools direct:

```go
CodeMode: &hastekit.CodeModeOptions{
    Include:      func(tool *agents.BaseTool) bool { return tool.Annotations.IsReadOnly() },
    MaxToolCalls: 50,              // for one script; default 100
    Timeout:      2 * time.Second, // the script's own computing, not its tools'; default 5s
},
```

- **A script's calls are ordinary tool calls.** Each goes through the agent's middlewares, tracing and stop handling, and is an activity or step of its own under Temporal and Restate. Calls made together with `Promise.all` run at the same time where the tools are read-only (`WithReadOnly`), and one after another where they are not.
- **Errors are thrown in the script.** One it does not catch ends it, and the model is told why and which tools had been called. A middleware's own error still ends the run.
- **A call can ask the user something.** An MCP elicitation pauses the run, and on resume the script carries on from that call without repeating the ones before it.
- **Function tools declare what they return**, from their output type. An MCP tool's result is declared as `any`, so the model may need to look at a sample first.
- **Clients see `run_code`, not the calls inside it.** Those are reported as its `tool.progress`.
- **Middlewares see `run_code` itself only in process.** Under a durable runtime, only the calls it makes go through them.

Scripts run in process, in a JavaScript VM that reaches nothing but the tools: no network, files or timers. Their time is bounded, but not their memory, so the VM is not a sandbox for hostile code. If your agent reads untrusted content and that matters to you, evaluate scripts elsewhere by setting `CodeModeOptions.Runner` to a `codemode.Runner` of your own.

See the [code mode example](examples/agents/19_code_mode/main.go).

#### Background Tool Execution

A tool that starts work outlasting the call answers with a `TaskID`. The run
does not wait: the model reads the tool's immediate output, carries on, and the
result is delivered later as its own turn.

`hastekit.NewBackgroundTool` is `NewTool` for that kind of work — write the
long-running function and it handles the rest:

```go
indexTool := hastekit.NewBackgroundTool(
    func(ctx context.Context, in IndexArgs, progress hastekit.ProgressReporter) (IndexResult, error) {
        for i, doc := range in.Docs {
            progress.Report(ctx, hastekit.ToolProgress{
                Progress: float64(i + 1), Total: float64(len(in.Docs)), Message: doc.Name,
            })
            index(doc)
        }
        return IndexResult{Indexed: len(in.Docs)}, nil
    },
    hastekit.WithName("index_docs"),
    hastekit.WithDescription("Index documents. Takes a while."),
)
```

The model gets an immediate answer naming the task, the run carries on, and
whatever the function returns is delivered to the thread when it returns.
Progress is nil-safe, so report freely whether or not anyone is listening, and
`WithStartedMessage` replaces what the model is told at the moment the task
starts. Every ordinary tool option — `WithName`, `WithDestructive`,
`WithNeedsApproval` — works the same way it does on `NewTool`.

The return value is encoded like an ordinary tool's, **unless it already is a
tool output** — then it travels as it is. That is how a task answers with an
image or a file rather than a line of JSON:

```go
chartTool := hastekit.NewBackgroundTool(
    func(ctx context.Context, in ChartArgs, progress hastekit.ProgressReporter) (*responses.FunctionCallOutputMessage, error) {
        png := render(in)
        return &responses.FunctionCallOutputMessage{
            Output: responses.FunctionCallOutputContentUnion{
                OfList: responses.InputContent{
                    {OfInputText: &responses.InputTextContent{Text: "chart rendered"}},
                    {OfInputImage: &responses.InputImageContent{ImageURL: utils.Ptr(png)}},
                },
            },
        }, nil
    },
    hastekit.WithName("render_chart"),
)
```

The function runs **off the run's path, not inside it**: in this process a
goroutine of the agent's, and under Temporal or Restate whatever that runtime
keeps for the task. That is why it is handed its arguments rather than closing
over them — it may well run somewhere the call that started it never reached,
so anything it needs has to travel in the arguments.

For work that has to be *started* now and only watched later — a job queued
with another service — implement `agents.BackgroundTool` yourself, which splits
starting from waiting:

```go
func (t *indexTool) Execute(ctx context.Context, params *agents.ToolCall) (*agents.ToolCallResponse, error) {
    job, err := t.client.StartIndexing(ctx)
    if err != nil {
        return nil, err
    }
    return &agents.ToolCallResponse{
        FunctionCallOutputMessage: &responses.FunctionCallOutputMessage{
            ID: params.ID, CallID: params.CallID,
            Output: responses.FunctionCallOutputContentUnion{
                OfString: utils.Ptr("Indexing started, job " + job.ID),
            },
        },
        TaskID: job.ID,
    }, nil
}

// AwaitTask blocks until the job is done. Poll it, subscribe to it, wait on a
// channel — whatever the service offers.
func (t *indexTool) AwaitTask(ctx context.Context, task agents.BackgroundTaskRef, progress agents.ProgressReporter) (agents.BackgroundResult, error) {
    for {
        job, err := t.client.Job(ctx, task.TaskID)
        if err != nil {
            return agents.BackgroundResult{}, err
        }
        progress.Report(ctx, agents.ToolProgress{
            Progress: job.Done, Total: job.Total, Message: job.Phase,
        })
        if job.Finished {
            return agents.BackgroundResult{Output: job.Summary}, nil
        }
        time.Sleep(5 * time.Second)
    }
}
```

Implementing `AwaitTask` is what makes a tool a background tool, and
`NewBackgroundTool` is one implementation of it. A `TaskID` from a tool without
it fails the run — the work has already started, and nothing would ever report
it. Anything the wait needs beyond the task id travels on
`ToolCallResponse.TaskPayload`, and comes back as `BackgroundTaskRef.Payload`.

**Where the result lands.** When the task finishes, the agent looks at the
thread:

- a run is still going — the result joins its queue and is folded in at the
  next iteration boundary, the same cadence as a steering message;
- the agent is idle — a new run starts with the result as its input, so the
  agent reports back without being asked.

After a handoff the task belongs to the agent the **run entered at**, not to
the specialist that started it: a specialist reached by handoff is running
inside someone else's run, so its own history is not that conversation and its
own broker is not that stream. The result therefore wakes the root agent, which
can route back into the specialist by sticky handoff.

Either way the result arrives as its own turn rather than as a second output
for the original call, which is not something a provider will accept: that call
was answered the moment the tool returned. `BackgroundResult.Output` is a
`*responses.FunctionCallOutputMessage` — the same shape a tool returns from
`Execute` — and its content blocks are carried into that turn intact, so an
image or a file survives the trip.

**Events on the run's stream.** Starting a task emits a
`background_task.started` chunk on the run that started it, carrying the tool
call it belongs to and the stream the task will publish progress on:

```json
{"type":"background_task.started","task_id":"job-41ff","call_id":"call_1",
 "tool_name":"index_docs","stream_id":"…"}
```

When the result lands, `background_task.completed` is published on the
thread's stream carrying the same identifiers — announced by the delivery
itself, which has the task, the call and the tool in hand. The agent loop is
not involved: what it receives is an ordinary user turn, because the call that
started the task was answered when the tool returned and a provider will not
accept a second output against it, so it would have to be told what it was
looking at.

On an idle thread the announcement is published in the moment between the
delivery claiming the channel and the woken run opening on it — so it arrives
*before* that run's first chunk. Readers hold back what precedes a run and emit
it once the run has opened, which keeps `RUN_STARTED` first as AG-UI requires.

Over AG-UI both arrive as CUSTOM events (`hastekit.background_task_started` /
`..._completed`).

**Progress.** The reporter handed to `AwaitTask` publishes the same
`tool.progress` chunks a tool can emit during `Execute`, keyed to the call that
started the task — so a client updates the row it already drew rather than
growing a new one.

Each task streams on a **channel of its own**, not the thread's. The thread's
channel belongs to whichever run holds it, and a run claiming it resets the
transcript — so a task publishing there would have its progress wiped by the
next turn, and what survived would be interleaved into another run's stream
keyed to a call that run never made. On its own channel, progress survives
whatever the thread does, replays to a client that subscribes late, and the
channel closes when the task ends.

The channel id is `hastekit.StreamIDForTask(namespace, threadID, taskID)`, and
is also recorded on the run's `BackgroundTasks` entry — so a UI can either
derive it or read it, and decide for itself whether to watch:

```go
taskStream := hastekit.StreamIDForTask("user-123", threadID, "job-41ff")
chunks, err := broker.Subscribe(ctx, taskStream)
```

Task ids are expected to be unique per task: two tasks sharing an id share a
channel.

**Waiting for tasks.** `agent.WaitForBackgroundTasks()` blocks until everything
in flight has been delivered. No run waits on it — that is the point — but a
process shutting down should.

**Under a durable runtime.** The wait has to outlive the call that started it,
which a goroutine cannot do once the activity or step it ran in has ended. Each
runtime supplies its own way of keeping one, so the tool interface is unchanged
and only the machinery behind it differs:

| Runtime | How the wait is kept | How an idle thread is woken |
|---|---|---|
| Local | a goroutine | `agent.Execute` |
| Temporal | a child workflow, `ParentClosePolicy: ABANDON`, running `AwaitTask` as a long activity | a child `_AgentWorkflow` |
| Restate | a one-way send to `BackgroundTaskService`, whose `Await` handler journals each step | a one-way `WorkflowSend` to `AgentWorkflow` |

The delivery decision itself — join a live run, or claim the thread and start
one — is `agents.DeliverBackgroundResult`, shared by all three. Getting it
wrong is the same mistake everywhere: joining a run that has ended strands the
result, and starting one that has not leaves two runs writing a single stream.

An agent with no runner at all fails a tool that returns a `TaskID`, with
`agents.ErrBackgroundUnsupported`, rather than starting work nothing will ever
report. Supply your own with `AgentOptions.BackgroundRunner` to teach another
runtime the trick.

> MCP tools cannot start background tasks yet — the protocol has no task
> concept for the client to carry.

### Skills

Give an agent a `SkillClient` to let it pull in skills on demand. A skill is a
folder containing `SKILL.md` and optional supporting files, and a store serves
one folder of them; `hastekit.NewSkillClient(store)` is how the agent reaches
it:

```text
skills/
├── changelog/
│   ├── SKILL.md
│   └── references/style.md
└── review/
    └── SKILL.md
```

Each `SKILL.md` needs YAML frontmatter with a `name`, equal to the folder's
name, and a `description`, followed by the instructions.

```go
skillStore, err := hastekit.NewDirSkillStore("./skills")
if err != nil { log.Fatal(err) }
agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name: "Release_Agent",
    LLM: model,
    SkillClient: hastekit.NewSkillClient(skillStore),
    Instruction: hastekit.NewPrompt("Help prepare releases.",
        prompts.WithResolver(prompts.DefaultResolvers()...)),
})
```

`hastekit.NewSkillStore(fsys)` reads any `fs.FS` the same way, such as an
`embed.FS` (pass `fs.Sub(embedded, "skills")`). The store is a static catalog:
every namespace sees the same skills, each on unless a run disables it with
`Input.Skills.Disable`. A malformed skill fails the listing. A folder store
reads the folder on every listing, so each run discovers added and removed
skills without reconstructing the agent; its catalog becomes a snapshot for
that run, and content is read on demand.

The prompt lists skill names such as `changelog`. One `read_skill` tool reads
the instructions, and any file in the skill's folder, of every enabled skill.
It does not list the folder for the model: SKILL.md should name the files worth
reading. Include `ResolveSkills` in the prompt resolvers to advertise the
catalog. Resend the selection on new turns and approval resumes. The embedded
UI's Skills menu lists the agent's skills and lets the user turn the optional
ones off, remembering choices once per browser.

When the agent's sandbox has the same folder — baked into its image or mounted
— `hastekit.WithSkillMountPath("/skills")` lists each skill at
`/skills/<name>/SKILL.md`, so the agent can open skills with its own tools too.
Putting the files there is up to you.

A store only lists and reads (`skills.Store`). The agent takes an
`agents.SkillClient`, which lists the skills and hands out `read_skill`;
`NewSkillClient` (`skills.NewClient`) builds one over any store. The Temporal and Restate runtimes
wrap the agent's client, as they wrap its MCP client, so listings and reads run
as activities or journaled steps. Hosts that keep skills per namespace, take
uploads, or store skills elsewhere implement `skills.Store` over their own
storage and serve their own upload routes; the SDK has no skill upload API. See [skills](pkg/agents/skills/README.md).

See [the dynamic skills example](examples/agents/15_dynamic_skills) for Go and UI usage.

#### Prompt resolvers

The system prompt is built by a chain of resolvers, each handed what the last produced along with the run's dependencies:

```go
type PromptResolverFn func(prompt string, deps *agents.Dependencies) (string, error)
```

A prompt starts with an empty chain and is used exactly as written — nothing appended, no templating. `prompts.DefaultResolvers()` is the standard set: `ResolveSkills`, `ResolveHandoffs`, `ResolveDeferredTools`, `ResolveTemplate` — the sections the agent contributes, then the `{{ placeholder }}` pass over the whole thing. Pass what you want, in the order you want; repeated calls accumulate:

```go
hastekit.NewPrompt("You help maintain this project's releases.",
    prompts.WithResolver(prompts.DefaultResolvers()...),
    prompts.WithResolver(func(prompt string, deps *agents.Dependencies) (string, error) {
        return prompt + "\n\n## House rules\n\nBe brief.", nil
    }),
)
```

### Middlewares

A middleware wraps what the agent does, middleware-style, so cross-cutting concerns — auth, budgets, quotas, audit, attachments — live in one place instead of inside every tool. A middleware can observe a call, change what goes in or what comes out, or answer in place of the real call.

`ToolCallMiddleware` wraps every tool call; `ModelCallMiddleware` wraps every call to the model. `hastekit.Middleware` is both. Embed the no-op half you have nothing to say on:

```go
// A budget check that has no interest in tools.
type credits struct {
    agents.NoopMiddleware
}

func (c *credits) WrapModelCall(next agents.ModelCallFunc) agents.ModelCallFunc {
    return func(ctx context.Context, call *agents.ModelCall, req *responses.Request) (*responses.Response, error) {
        if balanceFor(call.Principal.Attributes["tenant"]) <= 0 {
            // Answering is kinder than failing: the run ends with a message the
            // user can read rather than an error they cannot.
            return agents.ModelCallText("You're out of credits — top up to continue."), nil
        }
        resp, err := next(ctx, call, req)
        if err != nil {
            return nil, err
        }
        recordSpend(call.Principal.Attributes["tenant"], resp.Usage) // this one call's usage
        return resp, nil
    }
}

agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name:  "Assistant",
    LLM:   client.Model("OpenAI/gpt-4o-mini"),
    Tools: []hastekit.Tool{weatherTool},
    Middlewares: []agents.Middleware{&credits{}},
})
```

The tool-call side is the same, with the tool the call is against handed over alongside it. Combined with annotations, a policy middleware is a few lines:

```go
type policy struct {
    agents.NoopMiddleware
}

func (p *policy) WrapToolCall(next agents.ToolCallFunc) agents.ToolCallFunc {
    return func(ctx context.Context, tool *agents.BaseTool, call *agents.ToolCall) (*agents.ToolCallResponse, error) {
        if tool.Annotations.IsDestructive() && !allowed(call.Principal, call.Name) {
            // The tool never runs, and this stands in as its output.
            return agents.ToolCallResult(call, "Denied by policy."), nil
        }
        resp, err := next(ctx, tool, call)
        audit(call.Name, call.Principal, err)
        return resp, err
    }
}
```

Notes:

- **Answering is a return, not an error.** Return a result without calling `next` and the real call never happens; the model reads what you returned. An error of your own ends the run, and under Temporal or Restate it is not retried — what you refused once you would refuse again (`agents.IsToolCallAborted`, `agents.IsModelCallAborted`). An error `next` hands back is the tool's or the provider's — pass it through as it came, wrapped or not, and it keeps the classification the runtime gives that kind of failure.
- **Who the run is for comes along.** `call.Principal` is the `AgentInput.Principal` of the run: `agents.Principal{ID: "ada@acme.io", Attributes: map[string]string{"tenant": "acme"}}`. `ID` names who it is: AG-UI records their turns as sent by it, and traces carry it as `principal.id`. `Attributes` are your own facts about them, which the SDK reads none of; each is traced as `principal.<key>`. It is saved and traced with the run, so keep secrets out of it. The run hands it to every model call and tool call, to the sub-agents and background runs it starts, and across a durable runtime's boundaries, so a middleware never has to recover identity from a context value or a templating map. At the provider call the SDK binds the client to it (`llm.CallProvider`), so the gateway request names it: gateway middleware reads `llm.Request.Principal`, and a `ConfigStore` receives it as an argument, to resolve that tenant's provider credentials. Outside a run, bind a client yourself with `client.For(llm.Call{Principal: who})`. Name it from your authentication, never from a request body: per request with `agui.WithPrincipalResolver` (which also covers AG-UI's connector and routine routes), `mcpclient.WithPrincipalResolver` for a standalone connector handler, and `sdk.WithHTTPPrincipalResolver` for `NewHTTPHandler`, which ignores a principal in the body; `agents.WithA2APrincipalResolver` for a standalone A2A adapter; `workflow.HTTPConfig.PrincipalResolver` for workflow routes. A workflow called as a tool acts for its caller: its agent and MCP steps carry the caller's principal. A routine acts for whoever last created or redefined it, recorded as `Routine.Principal` (saved with the routine, never shown by the routine routes or tools); `routines.AgentExecutor.PrincipalResolver` sees that record when the routine fires, and can check that they may still act, refresh their facts, or refuse.
- **What the run was sent with comes along too.** `call.ForwardedProps` is the request's own data (AG-UI's `forwardedProps`), for this run only and never saved. `call.AppState` is the application's state for the thread: seeded by the caller (AG-UI's `state`), written by tools through `ToolCallResponse.AppStateUpdates`, and saved with each run. `call.Context` is the turn's context. None of them is identity and no connection depends on them; use `Principal` for that.
- **The run's bookkeeping is `RunState`.** `call.RunState` is a copy of it: step, usage, background tasks, activated deferred tools, and `ToolState`, where the SDK's own tools keep what they need for the thread (a sub-agent's thread, a sandbox, a paused workflow, an elicitation) through `ToolCallResponse.ToolStateUpdates`. Nothing a client sends reaches it. A handoff continues the same run, so its `RunState` and `AppState`; a sub-agent runs on its own thread with its own `RunState`, given the caller's `ForwardedProps` and `AppState` to start from.
- **The loop's model calls go through `WrapModelCall`.** They have an empty `call.Purpose`. A summary is not one of them: the summarizer calls its own LLM, bound to the run's principal, so a gateway middleware on that client sees it. Calls with a purpose never stream to the client. To make a one-off call outside any run through the same middleware, use `agent.CallModel(ctx, &agents.ModelCall{Principal: who, Purpose: "..."}, request)`.
- **The tool arrives as plain data.** `tool` is the same `*agents.BaseTool` its `GetToolDescriptor` returns — name, schema, annotations, meta — because the real tool may be a proxy for one running in another process. It is always non-nil.
- **Middlewares nest in registration order, the first outermost.** The first registered sees a request first and a result last. A middleware that answers without calling `next` skips every middleware inside it.
- **Wraps run inside the step that makes the call, never as steps of their own.** Under Temporal and Restate that is the tool activity or run step and the LLM activity or run step; locally it is the loop. What a wrap hands `next` is what the tool or provider sees, and what it returns is what the loop keeps — so `WrapToolCall` can rewrite a result before it is journaled, which is how the attachment middleware keeps file bytes out of every journal and transcript. Because a wrap is not journaled, it may run again if its step retries: keep it idempotent, and never write to the request or result you were handed.
- **A note for this call only.** To put something in front of the model once, hand `next` a copy of the request with a message appended. The loop keeps its own request, so the note is never stored and does not accumulate — the same treatment the loop gives its own "one turn left" reminder.
- **State is read-only here.** `call.AppState` and `call.RunState` are snapshots, on model calls and tool calls alike. Tools change them only through their response; a wrap reads what they wrote.

The SDK installs `agents.StopMiddleware` outside the configured tool and model
middleware. It watches the call's stream while the entire chain runs, including
attachment resolution. Tools retain their cancellation grace period; model
calls unwind through their context so streaming callbacks cannot outlive the
step. Custom model middleware must honor context cancellation.

Temporal installs it inside each tool/MCP/model activity, and Restate inside
the corresponding `restate.Run` callback. Workflow proxies do not watch live
stop signals. The worker translates stopped calls into non-retryable Temporal
errors or terminal Restate errors, and replay consumes that recorded outcome.
Background waits continue independently of the parent run's stop signal.
`RunStoppableTool` has been replaced by `StopMiddleware.WrapToolCall`; the
generic `RunStoppable` primitive remains available for custom runtime adapters.

History and prompt middleware use the same registration:

```go
type promptPolicy struct { agents.NoopMiddleware }

func (p *promptPolicy) WrapGetPrompt(next agents.GetPromptFunc) agents.GetPromptFunc {
    return func(ctx context.Context, deps *agents.Dependencies) (string, error) {
        prompt, err := next(ctx, deps)
        if err != nil { return "", err }
        return prompt + "\nCite sources for factual claims.", nil
    }
}

// On agents.AgentOptions or AgentConfig:
// Middlewares: []agents.Middleware{&promptPolicy{}},
```

Implement `WrapLoadMessages(next agents.LoadMessagesFunc)` and
`WrapSaveMessages(next agents.SaveMessagesFunc)` to wrap conversation persistence.
Their request structs carry the namespace, thread/run IDs, and, for saves,
messages and metadata. Return without calling `next` to serve cached history or
skip a write. Pass copies when modifying inputs or returned messages.
`WrapGetPrompt(next agents.GetPromptFunc)` receives the existing `Dependencies`.
History/prompt errors follow the underlying operation's runtime retry policy.

Custom runtime adapters can use `ExecuteLoadMessagesWithMiddleware`,
`ExecuteSaveMessagesWithMiddleware`, and `ExecuteGetPromptWithMiddleware` inside
their existing steps, or bind the real providers with `WrapHistoryPersistence`
and `WrapPromptProvider`. Middleware results are returned by that same step;
there are no separate middleware activities. Summary writes, ID/clock generation,
thread listing and full-transcript reads keep their existing behavior.

Agent retry and fallback policies can be configured alongside other middleware:

```go
import agentmiddleware "github.com/hastekit/agent-sdk-go/pkg/agents/middleware"

// In agents.AgentOptions:
Middlewares: []agents.Middleware{
    agentmiddleware.NewFallbackModels("Anthropic/claude-sonnet-4-5"),
    agentmiddleware.NewRetry(agentmiddleware.RetryConfig{MaxAttempts: 3}),
    // Attempt tracing and attachment middleware go inside these policies.
},
```

Fallback is outermost so each model gets its own retry budget. Targets use
`Provider/model`; the model client's existing provider configuration supplies
credentials. The SDK's gateway-backed model client supports explicit targets;
custom providers can implement `agents.ModelTargetProvider`. Changing targets
never changes the agent's bound model or the request stored in history. Retry
uses the gateway's transient-error classification, jittered backoff, and
`Retry-After` handling. Context cancellation and agent stop always end the chain.

Retries and fallback stop after the first published chunk, including stream
metadata. A failure after publication, or a policy's final failure, becomes a
terminal model error in Temporal and Restate so runtime error retries do not
restart the entire policy. All attempts execute inside the same model activity
or run step; short backoff waits occupy that execution. Individual attempts are
not separately journaled: worker loss or activity timeout can still restart the
step, and external stream delivery is not exactly-once. Budget activity timeouts
for the whole chain. Avoid also installing gateway retry/fallback middleware
under an agent policy, which would multiply attempts.

##### Routing

`agentmiddleware.NewRouter` picks the model for each run. It asks its decider
on the run's first model call and keeps that model for the rest of the run, so
a tool loop stays on one model and keeps its prompt cache; the user's next turn
decides again. The choice is kept in the run state, so a resumed or replayed
run (Temporal, Restate) does not decide twice. Only the loop's own calls are
routed: summaries and other calls with a purpose keep their model.

`NewTierDecider` decides with one choice question to a decision model (see
[Decisions](#decisions)):

```go
router := agentmiddleware.NewRouter(agentmiddleware.NewTierDecider(agentmiddleware.TierDeciderConfig{
    Model: client.Model("OpenAI/gpt-6-luna"), // or "TypeSafe/jev-latest"
    Tiers: []agentmiddleware.Tier{
        {Name: "fast", Description: "greetings and single-fact questions", Target: "Anthropic/claude-haiku-4-5"},
        {Name: "strong", Description: "multi-step planning that needs tools", Target: "OpenAI/gpt-5.5"},
    },
    MinConfidence: 0.5,      // a less confident choice goes to Default
    Default:       "strong", // also used when the decision fails
}))

// Router outermost, so a routed model that fails still falls back.
Middlewares: []agents.Middleware{router, agentmiddleware.NewFallbackModels("Gemini/gemini-3-flash"), retry}
```

The decision model reads the last 20 items of the request, starting at a user
message (`TierDeciderConfig.Input` changes that). A tier with no `Target`, a
decision that fails with no `Default`, or a custom `Decider` that returns an
error all keep the agent's own model. For rules instead of a model, pass a
`agentmiddleware.DeciderFunc`.

Every reply records the routing behind it in `Generation.Routing`: the target,
tier, confidence, a reason (`decided by gpt-6-luna`, `decision failed: …;
default tier`), and `Pinned` on the calls that kept the run's choice.

Each attempt gets a fresh top-level request and call-metadata copy. As with all
agent middleware, nested content is read-only: copy any nested values before
modifying them. Middleware inside retry can execute more than once; accounting
and tracing should distinguish attempts from the overall call. Model-specific
options and provider-owned file IDs must be compatible with fallback targets;
application attachment references can be resolved by attachment middleware.

Migration: `Hooks` is now `Middlewares`, `agents.Hook` is `agents.Middleware`,
and `ExecuteWrappedModelCall` / `ExecuteWrappedToolCall` are now
`ExecuteModelCallWithMiddleware` / `ExecuteToolCallWithMiddleware`. Built-in
attachment middleware lives in `pkg/agents/middleware` as `AttachmentMiddleware`.
Embed `agents.NoopMiddleware` for the operations you do not override. The root
package exposes `AgentMiddleware`; its existing `Middleware` alias continues
referring to gateway middleware.

A budget that covers every model call, summaries and calls outside any agent
included, belongs on the LLM client instead, as a gateway middleware: it reads
who the call is for from `llm.Request.Principal`, and declines with
`&llm.DeclinedError{Reply: "..."}`. The gateway never retries or falls back on
it; the agent answers a declined turn with `Reply` in the model's place, and a
summarizer skips a declined summary, leaving history as it is.

Migration: summarizers call their own LLM again, for the run's principal.
`history.HistorySummarizer.Summarize(ctx, who, msgIdToRunId, messages,
contextTokens)` and `ConversationRunManager.GetMessages(ctx, agentName, who,
observer)` take the principal; `history.ModelCaller`, `agents.NewModelCaller`,
`agents.ModelCallPurposeSummary` and `agents.ErrModelCallSkipped` are gone.
`LLMHistorySummarizerOptions.LLM` is back; `ModelName` routes the summary to
another model through it. The Temporal and Restate summarizer wrappers take the
summarizer alone.

Migration: nothing about who a model call is for travels on a
`context.Context` any more.

- `gateway.ConfigStore.GetProviderConfig` takes the principal as its second
  argument.
- `routines.Service.Create(ctx, who, definition)` and
  `Update(ctx, who, id, definition)` take the principal the routine will act
  for. The routine tools pass the calling run's, and the HTTP routes the one
  `HTTPConfig.PrincipalResolver` names. Without a `PrincipalResolver`,
  `AgentExecutor` runs a routine for its recorded principal; routines saved
  before this have none.
- `RunContext` is gone, from `AgentInput`, `ToolCall`, `ModelCall`,
  `BackgroundTaskRef` and prompt `Dependencies`. Per-request data is
  `ForwardedProps` (`{{ForwardedProps.x}}`); the application's state for the
  thread is `AppState` (`{{AppState.x}}`), which replaces `run.State`,
  `ToolCall.State` and `ModelCall.State`. AG-UI maps `forwardedProps` and
  `state` onto them and no longer captures request headers; A2A requests put
  their details in `ForwardedProps["A2A"]`.
- What the SDK's own tools keep is `RunState.ToolState`, written through
  `ToolCallResponse.ToolStateUpdates` (was `StateUpdates`) and read with
  `call.ToolState(key)`. Application tools write `AppStateUpdates`.
- `routines.AgentExecutor.ContextResolver` is `ForwardedPropsResolver`, and a
  routine's runs no longer carry `routine_id`, `routine_agent` or
  `routine_occurrence_id`: those are the run's `GroupID`, its saved
  `agent_name`, and its thread. `workflow.HTTPConfig.RunContextResolver` is
  `ForwardedPropsResolver`.
- `AgentInput.SessionID` is `ConversationID` (JSON `conversation_id`, was
  `shared_session_id`), as are `ToolCall`'s, `ModelCall`'s,
  `BackgroundTaskRef`'s and `Scope`'s; templates read `{{Thread.ConversationID}}`.
  Durable runs in flight across the deploy lose it and settle a new one from
  their thread.
- `NewHTTPHandler` ignores `principal` and `namespace` in the request body;
  pass `WithHTTPPrincipalResolver`.
- `WithNamespaceResolver` (AG-UI, `mcpclient`, `agentconfig`) and
  `NamespaceResolver` (`routines.HTTPConfig`, `workflow.HTTPConfig`) are gone:
  the principal resolver returns the namespace as `Principal.Namespace`.
- The namespace lives only on the principal. `AgentInput`, `ToolCall`,
  `ModelCall`, `BackgroundTaskRef`, `Scope` and Restate's `WorkflowInput` lose
  their `Namespace` field (and its `"namespace"` JSON key); read
  `Principal.Namespace` instead. The HTTP and AG-UI handlers give a principal
  with no namespace `"default"`. Templates still read `{{Namespace}}`, the same
  as `{{Principal.Namespace}}`.
- `agents.Scope` is gone, with `AgentInput.Scope()` and `ToolCall.Scope()`:
  everything that took a `Scope` takes the `agents.Principal`
  (`MCPClient.ListTools(ctx, who, selection...)`, `MCPToolset.ListTools`,
  `SkillClient.ListSkills`/`GetSkillTools`, `mcpclient.Store`,
  `CredentialProvider.Resolve`, `skills.Store`). `Scope.TemplateData()` is
  `agents.PrincipalTemplateData(who)`. Header and env templates no longer read
  `{{Thread.ID}}` or `{{Thread.ConversationID}}`; per-call `Meta` still does.
  `mcpclient.Credential.Principal`, the pooling key string, is `Identity`.
- Stores and handlers take the principal where they took a namespace string,
  and read `who.Namespace`: `history.ConversationPersistenceAdapter`
  (`LoadMessages`, `SaveMessages`, `SaveSummary`), `ThreadLister.ListThreads`,
  `TranscriptReader.LoadTranscript`, `TranscriptPageReader.LoadTranscriptPage`,
  `history.NewRun`, `LoadTranscript` and `LoadTranscriptPage`;
  `LoadMessagesRequest`/`SaveMessagesRequest` carry `Principal`;
  `attachments.UploadStore` (`Put`, `Lookup`), `ReferenceStore`,
  `Resolver.Lookup`/`Resolve`, `middleware.PrepareAttachments`, and
  `attachments.NewHTTPHandler`'s resolver, which returns a principal;
  `agents.Registry` (`Agent`, `AgentNames`), `agentconfig.Store`,
  `agentconfig.Registry` (`Snapshot`, `Choices`) and `WithChoices`;
  `mcpclient.CredentialStore`, `OAuthClientStore`, `CredentialUpdater` and
  `OAuthCredentialProvider.Disconnect`. Stream IDs (`StreamIDForThread`,
  `StreamIDForTask`), sandbox sessions and `attachments.FileStore.SessionDir`
  stay keyed by namespace. The Temporal history activities take the principal
  as their first argument: let in-flight workflows drain before deploying.
- Routines keep only their principal: `Routine.Namespace` is gone, and a
  routine belongs to `Routine.Principal.Namespace`. Scheduled runs act for the
  stored principal, so they carry its ID and attributes, not only its
  namespace. `Service.Create(ctx, who, d)`, `Update(ctx, who, id, d)`, `List`,
  `Get`, `SetEnabled` and `Delete`, `Store`, `Scheduler`
  (`Status`, `RunNow`, `StopRun`), `Executor.HasAgent` and
  `AgentLister.AgentNames` take a principal. Routines saved with a
  `"namespace"` beside the principal still load. The HTTP routes and tools
  still show a routine's `namespace` and never its principal.
- `gateway.AddContext`/`GetContext` and `gateway.WithProviderConfigKey` are
  gone, with Temporal's `ProviderConfigKeyPropagator` and Restate's
  `ProviderConfigKey` inputs. Set `AgentInput.Principal` and resolve the
  credential from it in your `ConfigStore`.
- `gateway.LLMGatewayAdapter` is now `HandleRequest` and
  `HandleStreamingRequest`, taking the `llm.Request` that names the principal.
- `LLMClient.NewStreamingResponsesForModel(ctx, target, req)` is
  `client.For(llm.Call{Target: target}).NewStreamingResponses(ctx, req)`.

Migration: MCP servers, credential providers and stores take an `agents.Scope`
where they took a namespace and a run context.

- Header and env templates read the scope only. Move `{{Header.X_Tenant}}` and
  the like to `{{Principal.ID}}`, `{{Principal.Attributes.<key>}}` or
  `{{Thread.ID}}`, and set those on
  `AgentInput.Principal`. A value that is only known per turn belongs in
  `ServerConfig.Meta`, which reads the turn's context, forwarded props and app
  state.
- `agents.MCPClient.ListTools(ctx, scope, selection...)`,
  `agents.MCPToolset.ListTools(ctx, scope)`,
  `agents.SkillClient.ListSkills(ctx, scope)` and `GetSkillTools(scope, skills)`.
- `mcpclient.Store.ListServerConfigs(ctx, scope)`,
  `mcpclient.CredentialProvider.Resolve(ctx, scope, server)`,
  `mcpclient.Client.ListServers(ctx, scope)`.
- `skills.Store.ListSkills(ctx, scope)` and `ReadSkill(ctx, scope, name, file)`.
- A header or env template that names something the scope does not hold fails
  the connection; it used to be sent as written or as `<no value>`. A metadata
  template naming a value the call lacks resolves to the empty string.
- Temporal: the MCP and skill activities take a scope, so their argument lists
  changed. Let in-flight workflows drain before deploying, or an activity
  scheduled by the old code fails to decode under the new.

Migration: a turn's context is `AgentInput.Context`, and the agent renders it.

- The AG-UI handler no longer appends the `<context>` block to the message. A
  tool reads `call.Context` (`agents.ContextValues(call.Context)` as a map).
  `{{Context.x}}` in prompts and per-call metadata resolves as before.
- A caller that built the `<context>` block itself sets `AgentInput.Context`
  instead.
- `agui.InputContext` is an alias of `agents.ContextItem`.
- `Scope.CallTemplateData(runContext)` is `ToolCall.TemplateData()`.

#### Limiting tool response size

`ToolResponseMiddleware` replaces oversized tool output with a bounded text excerpt.
When an attachment store is configured, it also saves the full response and
includes file metadata. It runs inside the
tool's execution step, before the result enters conversation or workflow history:

```go
Middlewares: []agents.Middleware{
    middleware.NewToolResponseMiddleware(middleware.ToolResponseMiddlewareConfig{
        Store:            attachmentStore,
        MaxResponseBytes: 32 << 10, // 32 KiB, including the replacement metadata
        MaxSummaryBytes:  2 << 10,  // 2 KiB excerpt; no extra LLM call
    }),
    middleware.NewAttachmentMiddleware(middleware.AttachmentMiddlewareConfig{
        Store: attachmentStore,
    }),
},
```

Text output is saved verbatim as `.txt` or `.json`; multipart output is saved as
a JSON array. Filenames use `tool-response-<call_id>`, remaining stable across retries
of the same call. The store may choose a distinct stored filename to keep uploads
immutable. The limit counts UTF-8 bytes for strings and JSON bytes for multipart
content, rather than tokens. Output at or below the limit is unchanged. Zero or
negative settings use the defaults shown above.

The replacement includes `file_id`, `original_filename`, `mime_type`, `size_bytes`,
`summary`, and the store's `mount_path` when configured. The excerpt previews text;
for multipart results it also reports content counts without repeating inline
media bytes. It is shortened further if necessary to keep the replacement within
`MaxResponseBytes`. Attachment hydration does not reload the offloaded file into
the model request. Provide attachment-reading tools or a sandbox mount so the
agent can inspect the saved response selectively.

`Store` is optional. Without it, the replacement includes only the original size,
media type, excerpt, and guidance to request fewer results, paginate, filter, or
use another tool to read smaller sections from the source. It explicitly says the
full response was not saved and contains no file ID, filename, or mount path.

Uploads use `ToolCall.Principal.Namespace` and `ToolCall.ConversationID`. IDs, state updates,
interrupts, and background-task metadata are preserved and are not counted toward
the output limit. Tool errors pass through unchanged. Upload or metadata failures
from a configured store, and a limit too small to hold replacement metadata, abort the middleware
instead of leaking the oversized result. The store's own upload limit still applies;
configure it for the largest result you expect to offload. Retried tool steps may
create another immutable attachment.

When combining the two middlewares, register the response limiter first as shown.
Results pass through attachment externalization first, then through the size check.

### Conversation History

Enable conversation memory across interactions:

```go
// Create a file-backed conversation manager
memory, err := hastekit.OpenFileHistory("./conversations")
if err != nil { log.Fatal(err) }
defer memory.Close()

agent := hastekit.MustNewAgent(&hastekit.AgentConfig{
    Name:        "Memory Agent",
    Instruction: hastekit.NewPrompt("You are a helpful assistant."),
    LLM:         model,
    History:     memory, // Enable history
})

threadID := uuid.NewString()

// First interaction
handle, err := agent.Execute(context.Background(), &agents.AgentInput{
    Principal: agents.Principal{Namespace: "user-123"}, // Bucket conversations by namespace
    ThreadID:  threadID,
    Message: history.Message{
        Messages: []responses.InputMessageUnion{
            responses.UserMessage("My name is Alice."),
        },
    },
})
out, err := handle.Result()

// Continue conversation — pass the same ThreadID to keep context.
handle, err = agent.Execute(context.Background(), &agents.AgentInput{
    Principal: agents.Principal{Namespace: "user-123"},
    ThreadID:  threadID,
    Message: history.Message{
        Messages: []responses.InputMessageUnion{
            responses.UserMessage("What's my name?"),
        },
    },
})
out, err = handle.Result()
```

The built-in memory and file history adapters scope thread IDs, run IDs, and summaries by namespace. The same IDs can coexist in different namespaces. Reads use the exact namespace, including the empty namespace; only `ListThreads` treats an empty namespace as a request to list all namespaces.

Passing `ThreadID` alone continues from the thread's tip. To branch from a specific earlier turn instead — a retry, or an edit of an earlier message — set `PreviousRunID` to the `RunID` of the run you want to continue from:

```go
out, _ := handle.Result()

handle, err = agent.Execute(ctx, &agents.AgentInput{
    Namespace:     "user-123",
    ThreadID:      threadID,
    PreviousRunID: out.RunID, // continue from this run, not the thread tip
    Message:       history.Message{ /* ... */ },
})
```

#### Compaction

`summariser.NewLLMHistorySummarizer` keeps a long thread inside the context window. Once the context passes `TokenThreshold`, it summarizes everything before the recent tail. The tail is the last `KeepRecentCount` runs, capped at `KeepRecentTokens` (default 15000, at most half the threshold). Because of the cap, a single run whose tool calls fill the window is compacted while it works. The cut never separates a tool call from its output.

```go
summarizer := summariser.NewLLMHistorySummarizer(&summariser.LLMHistorySummarizerOptions{
    LLM:              client,
    Instruction:      prompts.New("Summarize for the assistant."),
    TokenThreshold:   150000,
    KeepRecentTokens: 15000,
})
memory := history.NewConversationManager(persistence, history.WithSummarizer(summarizer))
```

Each compaction updates the previous summary rather than starting again. Only what the model is sent changes; history keeps every message. The cut is stored with the run state, so the next turn, a resumed approval or a durable replay starts from the compacted view.

If the provider still refuses a request as too long (`llm.IsContextOverflow`), the loop compacts harder and retries. Each retry keeps less of the tail: 100%, 50%, 25%, then nothing. After that, the refusal is returned. A summarizer opts into this by implementing `history.ForcedSummarizer`; the LLM summarizer does. Under Temporal and Restate an overflow is never retried as is: the LLM step fails with `ContextOverflow` / code 596 and the workflow compacts. Summarization events carry a `reason` of `auto` or `overflow`.

#### Which model wrote a message

Every model reply and summary is stored with a `Generation`. It records the provider and model that answered, the provider's response id, and that one call's token usage:

```go
for _, bundle := range row.Messages {
    if g := bundle.Generation; g != nil {
        fmt.Println(g.Provider, g.Model, g.Usage.TotalTokens)
    }
}
```

The gateway records the model that actually answered, after any routing or fallback. When the provider reports its exact model version, that version is stored. When a router chose the model, `Routing` says how (see [Routing](#routing)). A reply a middleware gave without calling a model has no `Generation`. Threads read back through AG-UI carry `metadata.provider` and `metadata.model` on assistant and reasoning messages.

#### Switching models mid-thread

A thread can move between providers, even in the middle of a tool loop. Before each call, the gateway fixes up the history for the provider it is about to call:

- **Reasoning:** reasoning is tagged with the provider that produced it, and moves as it is between models of the same provider. Signatures and encrypted content only work at the provider that made them, so another provider gets only the reasoning's text (reasoning with no text is dropped). Gemini takes that text as a thought. Anthropic, Bedrock and OpenAI take only reasoning they signed, so for them it becomes assistant text wrapped in `<thinking>` tags.
- **Tool call ids:** ids are rewritten to the `[a-zA-Z0-9_-]` characters Anthropic and Bedrock require, and cut to 64 characters for Bedrock. A call and its result are rewritten the same way, so they still match.
- **Gemini signatures:** a tool call from another model gets Gemini's documented placeholder signature when it falls in the current turn, where Gemini 3 requires one. Gemini's own thought signatures are removed before a request goes to OpenAI or xAI.

#### Reading a thread back

To render a thread — a chat window, an audit view — use `LoadTranscript`:

```go
transcript, err := memory.LoadTranscript(ctx, "user-123", threadID)
```

It returns the thread as written. That is deliberately not what the agent reads for itself: the agent's own history load is summary-aware, replacing the turns a summary covers with the summary, which is what keeps a long thread inside the context window. Right for the model, wrong for a UI — asking the summary-aware path for a whole summarized thread is exactly when the substitution kicks in, and the window loses its own early turns.

Adapters implement `history.TranscriptReader` to support this; the built-in in-memory and file adapters both do.

### Durable Agents

Create fault-tolerant agents that survive crashes and failures:

Register worker agents with a runtime instance. Registrations are isolated by
instance and must finish before `Serve` starts. Register specialists as well as
entry agents when they execute through that runtime. Do not mutate handoffs or
configuration while the worker is serving.

```go
broker, err := hastekit.NewRedisStreamBroker("localhost:6379", "", 0)
if err != nil { log.Fatal(err) }

rt, err := hastekit.NewTemporalRuntime("localhost:7233", broker)
if err != nil { log.Fatal(err) }
defer rt.Close()

agent, err := hastekit.NewAgent(&hastekit.AgentConfig{
    Name: "DurableAgent", LLM: model,
    Instruction: hastekit.NewPrompt("You are a helpful assistant."),
}, hastekit.WithRuntime(rt))
if err != nil { log.Fatal(err) }

registry := hastekit.NewRegistry()
if err := registry.Register(agent); err != nil { log.Fatal(err) }
// The invoking application's HTTP server uses hastekit.NewHTTPHandler(registry).
// The worker process blocks here until ctx is canceled:
if err := rt.Serve(ctx); err != nil { log.Fatal(err) }
```

Both runtime constructors require a non-nil broker; there is no in-memory
fallback. Use Redis or another shared broker across processes. An explicitly
supplied in-memory broker is suitable only when callers and workers share the
same instance in one process. `WithRuntime(rt)` gets the broker from the runtime; ordinary local agents still default to an in-memory broker.

For Restate, create `NewRestateRuntime("http://localhost:8080", broker)` with the
Restate ingress URL. Construct agents with `NewAgent` and `WithRuntime` in the same way, then run
`rt.Serve(ctx, "localhost:9081")`. Register that local service address as a
Restate deployment. The ingress URL and the service listen address are separate.
`Serve` waits for shutdown; `Close` stops serving and releases owned resources.

See the [Temporal example](examples/agents/9_temporal_agent/main.go) and
[Restate example](examples/agents/8_restate_agent/main.go) for worker and HTTP
serving in one process with signal-driven shutdown.

## Documentation

- **[Full Documentation](https://docs.hastekit.ai/hastekit-sdk/introduction)** - Comprehensive guides and API reference
- **[Getting Started](https://docs.hastekit.ai/hastekit-sdk/setting-up)** - Setup and first steps
- **[Agent Guide](https://docs.hastekit.ai/hastekit-sdk/agents/simple-agent)** - Build AI agents
- **[Tool Integration](https://docs.hastekit.ai/hastekit-sdk/agents/tools/function-tools)** - Custom tools and MCP
- **[Durable Execution](https://docs.hastekit.ai/hastekit-sdk/agents/durable/restate)** - Fault-tolerant agents
- **[API Reference](https://pkg.go.dev/github.com/hastekit/agent-sdk-go)** - Go package documentation

## Examples

Explore complete working examples in the [documentation repository](https://github.com/hastekit/hastekit-docs/tree/master/examples):

### Agents
- [Simple Agent](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/1_simple_agent)
- [Tool Calling Agent](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/2_tool_calling_agent)
- [Multi-Turn Conversation](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/3_agent_multi_turn_conversation)
- [MCP Tools](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/4_agent_with_mcp_tools)
- [Agent as a Tool](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/5_agent_as_a_tool)
- [Human-in-the-Loop](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/6_human_in_the_loop)
- [Serving Agents](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/7_serving_agents)
- [Restate Agent](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/8_restate_agent)
- [Temporal Agent](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/9_temporal_agent)
- [Agent with Sandbox](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/10_agent_with_sandbox)
- [Sandbox Bash Tool](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/11_agent_with_sandbox_bash_tool)
- [Agent Handoff](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/12_agent_handoff)
- [MCP Tools over stdio](https://github.com/hastekit/hastekit-docs/tree/master/examples/agents/14_agent_with_stdio_mcp_tools)

## Supported Providers

| Provider | Text | Streaming | Tool Calling | Vision | Embeddings | Image Gen | Image Edit | Speech | Transcription | Decisions |
|----------|:----:|:---------:|:------------:|:------:|:----------:|:---------:|:----------:|:------:|:-------------:|:---------:|
| **OpenAI** | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| **Anthropic** | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Gemini** | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| **xAI** | ✅ | ✅ | ✅ | ✅ | ❌ | ✅ | ✅ | ✅¹ | ❌ | ❌ |
| **Bedrock** | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **ElevenLabs** | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ✅ | ✅ | ❌ |
| **Sarvam** | ✅² | ✅² | ✅² | ✅² | ❌ | ❌ | ❌ | ✅³ | ✅ | ❌ |
| **DeepSeek** | ✅² | ✅² | ✅² | ✅² | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Moonshot** (Kimi) | ✅² | ✅² | ✅² | ✅² | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **Z.ai** (GLM) | ✅² | ✅² | ✅² | ✅² | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ |
| **TypeSafe** (Jev) | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ❌ | ✅ |

¹ Non-streaming only — xAI has no `NewStreamingSpeech`.
² Served by the chat-completions bridge (see below); vision depends on the model.
³ `NewStreamingSpeech` synthesizes in one call and emits a single audio delta — Sarvam's incremental TTS is a WebSocket API, not an HTTP stream.

**Text** is the Responses API (`NewResponses`), which is what agents use. OpenAI additionally implements the older Chat Completions API (`NewChatCompletion` / `NewStreamingChatCompletion`); so do the bridged providers below.

Sarvam, DeepSeek, Moonshot and Z.ai speak the OpenAI `/chat/completions` format but have no `/responses` endpoint. They are served by `providers/openaicompat`, a generic translation in both directions: a native Responses request becomes a chat completion (instructions → system message, parallel function calls collapsed onto one assistant message, tool results → `tool` messages, `text.format` → `response_format`), and the reply — including a streamed one — is reassembled into Responses output items and events. `reasoning_content` becomes a native reasoning item. Server-side tools (web search, image generation, code interpreter) have no equivalent and are dropped from the request. Default base URLs: Sarvam `https://api.sarvam.ai`, DeepSeek `https://api.deepseek.com`, Moonshot `https://api.moonshot.ai/v1`, Z.ai `https://api.z.ai/api/paas/v4` — each overridable through `BaseURL` on the provider config (Moonshot's mainland endpoint, Z.ai's Coding Plan or Zhipu endpoints, a self-hosted proxy).

Any other OpenAI-compatible endpoint can be added the same way: point `openaicompat.NewClient` at its base URL.

`ProviderOllama` and `ProviderOpenRouter` are not in the table because their capabilities aren't the SDK's to state: both are served by the OpenAI client, so every method is wired up and each call is passed straight through. What actually answers depends on the endpoint and the model behind it. OpenRouter defaults to `https://openrouter.ai/api/v1`; Ollama needs an explicit `BaseURL` on its provider config.

> A ❌ is not a graceful "unsupported" error, except for decisions, which return `base.ErrDecisionsUnsupported`. Unimplemented methods fall through to the embedded base provider, where the text and embedding methods `panic` and the media methods return `(nil, nil)` — so a call for a capability a provider doesn't have will either crash or hand back a silent nil. Check this table before reaching for a non-text method on a non-OpenAI provider.

## Architecture

```
agent-sdk-go/
└── pkg/
    ├── agents/              # Agent orchestration, middlewares, tool annotations
    │   ├── runtime/         # Durable execution runtimes
    │   │   ├── restate_runtime/
    │   │   └── temporal_runtime/
    │   ├── agentstate/      # Run status and state
    │   ├── history/         # Conversation management
    │   ├── mcpclient/       # MCP tool integration
    │   ├── prompts/         # Prompt construction
    │   ├── sandbox/         # Sandboxed execution
    │   ├── streambroker/    # Stream brokers (memory, Redis)
    │   └── tools/           # Built-in tools
    ├── agui/                # AG-UI protocol + embedded chat UI
    ├── gateway/             # LLM gateway
    │   ├── llm/             # LLM request/response types
    │   └── providers/       # Provider implementations
    │       ├── openai/      # anthropic, gemini, xai, bedrock,
    │       ├── openaicompat/# chat-completions <-> responses bridge
    │       └── sarvam/      # deepseek, moonshot, zai, elevenlabs, ...
    ├── hastekitgateway/     # HasteKit Gateway adapters
    ├── knowledge/           # Knowledge / retrieval
    ├── telemetry/           # Tracing and metrics
    └── utils/               # Utilities
```

Runnable examples live in the [documentation repository](https://github.com/hastekit/hastekit-docs/tree/master/examples) — see [Examples](#examples) above.

## Contributing

We welcome contributions! Please see our [contributing guidelines](CONTRIBUTING.md) for details.

## License

This project is licensed under the Apache License 2.0 - see the [LICENSE](LICENSE) file for details.

## Support

- **Documentation**: [docs.hastekit.ai](https://docs.hastekit.ai)
- **Issues**: [GitHub Issues](https://github.com/hastekit/agent-sdk-go/issues)
- **Discussions**: [GitHub Discussions](https://github.com/hastekit/agent-sdk-go/discussions)

## Related Projects

- [HasteKit Gateway](https://github.com/hastekit/hastekit-ai-gateway) - LLM Gateway with observability and agent builder
- [HasteKit Docs](https://github.com/hastekit/hastekit-docs) - Documentation and examples

---


## Attachments backed by your own storage

Images and documents can use an immutable `attachment://...` reference in `file_id` instead of storing base64 in
conversation history. The SDK includes a private filesystem store, replaceable
`Store`/`UploadStore` interfaces, and a shared bounded cache. One middleware,
`middleware.NewAttachmentMiddleware`, keeps the bytes out of everything durable in both
directions: it stores what a tool returns inline and replaces it with a
reference, externalizes complete model-generated images before the response
leaves the model call, and resolves every reference back into inline provider
data inside a later model call. Generated-image items keep the shared Responses
shape by carrying the reference in `image_generation_call.result`. Complete live
image events carry that reference too, while binary partial-image previews are
suppressed; other streaming remains unchanged. Without the middleware, native
provider streaming still passes through as before. Add the middleware to an
agent to turn attachment support on for it; the LLM client is not involved, and
sends exactly the request it is handed.

See [owned attachments](pkg/attachments/README.md) for local setup, caching, and
Temporal/Restate configuration.

Pass `agui.WithAttachmentStore(store)` to the embedded web handler to enable
`/api/agui/attachments/` upload/download APIs and the chat file picker. The
[sample chat](samples/attachments/main.go) demonstrates the full attachment flow. Uploads accept original files including
DOCX, CSV, TXT and audio. Images use image inputs; other files use native file
inputs. The middleware resolves file references to base64 data with the stored
MIME type and filename; it does not extract text, transcribe, or convert formats.
The selected provider decides whether it supports a file's type. Non-image
files are served as downloads, and upload/dispatch size limits still apply.

### YAML workflows

Build workflows from YAML and expose them as agent tools with human-input pause/resume.
See the [workflow guide](pkg/workflow/README.md) and the
[approval example](examples/workflow/yaml/review.yaml).
