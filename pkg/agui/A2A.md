# A2A

`web.Handler` and `web.Serve` expose every registered agent under `/api/agui/a2a/`
using A2A 1.0 JSON-RPC, implemented with `github.com/a2aproject/a2a-go/v2` v2.5.0.
Existing AG-UI endpoints remain available alongside A2A.

| Endpoint | Purpose |
| --- | --- |
| `GET /api/agui/a2a/` | Directory with `name`, `url`, and `agentCardUrl` for each agent |
| `GET /api/agui/a2a/{agent}/.well-known/agent-card.json` | Standard agent discovery card |
| `POST /api/agui/a2a/{agent}` | JSON-RPC requests; the trailing-slash form also works |

The underlying `agui.NewHandler` uses relative routes. Mount it with
`mux.Handle("/api/agui/", http.StripPrefix("/api/agui", agui.NewHandler(registry)))`
when serving without the embedded UI. For a reverse proxy, pass
`agui.WithA2ABaseURL("https://agents.example.com")`; include an external path
prefix in that URL when needed. Otherwise cards use the request's scheme and
Host. Forwarded headers do not override that origin.

## Sending messages

```sh
curl http://localhost:8080/api/agui/a2a/
curl http://localhost:8080/api/agui/a2a/Assistant/.well-known/agent-card.json
curl http://localhost:8080/api/agui/a2a/Assistant \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":"1","method":"SendMessage","params":{"message":{"messageId":"message-1","role":"ROLE_USER","parts":[{"text":"Explain what you can help with."}]}}}'
```

The result contains a task with its ID, context ID, status, and output artifacts.
Use the same `contextId` on subsequent messages to continue the conversation.
Each new message without a task ID creates a new A2A task. Use a new `messageId`
for every turn. To continue an input-required task, send its `taskId` instead.
A2A context IDs map to separate conversation threads for each agent, within the
host-resolved namespace; they do not alias arbitrary AG-UI thread IDs.

A message sent in a context that already has a task running waits for that task
and is then answered as a task of its own. To add to the running task instead,
name it: see [Messages for a task that is still
working](#messages-for-a-task-that-is-still-working). This holds within one
process; tasks of one context on two replicas are not held apart.

Supported methods include `SendMessage`, `SendStreamingMessage`, `GetTask`,
`ListTasks`, `CancelTask`, and `SubscribeToTask`. For streaming, use
`SendStreamingMessage` and `curl -N`; the response is SSE. Text deltas update one
artifact, followed by a final authoritative replacement and a completed status.
`SendMessage` blocks until completion or an input-required pause by default;
`configuration.returnImmediately: true` returns a task while execution continues.

```json
{"jsonrpc":"2.0","id":"2","method":"GetTask","params":{"id":"TASK_ID"}}
```

Replace the method with `CancelTask` to stop that task. Cancellation signals the
agent's stream broker, including work dispatched through a durable runtime.
Execution errors produce a failed task; malformed or unsupported input produces
an A2A error rather than a successful empty response. Disconnecting the HTTP
stream does not cancel the task; use `CancelTask` explicitly.

## Content and skills

The adapter accepts text and JSON data parts. Ordinary JSON data is passed as
user content. Agents configured with structured output return JSON data artifacts.
Binary/file input parts are rejected; file transport, push notifications, and
extended cards are not advertised by the default cards. Internal reasoning and
tool arguments are not emitted as user-visible text artifacts.

Skills are configured by the host. Message metadata and JSON data parts have no
special skill-selection or interrupt-resolution semantics. Request metadata is
available under `RunContext.A2A.metadata`; it cannot override namespace or
execution IDs.
The `Header` run-context field uses the same conventions as AG-UI: `X-*`
headers are forwarded with dashes turned into underscores (`X_Tenant`).
`Authorization`, cookies and `X-*` headers whose names look like credentials or
identity assertions (containing `auth`, `token`, `secret`, `key`, `session`,
`jwt`, `oidc` and similar) are never forwarded, because RunContext is persisted
with the run. A `{{Header.Authorization}}` MCP header template therefore no
longer receives the caller's token: supply per-user tokens through an
`mcpclient.CredentialProvider` instead (see `pkg/agents/mcpclient/OAUTH.md`).

## Tasks requiring input or authorization

Pauses use standard A2A task states and ordinary text status messages:

- `TASK_STATE_INPUT_REQUIRED` requests additional information. Elicitation
  messages and any requested JSON schema are described in the status text.
  Send an ordinary text or JSON data message on the same `taskId`.
- `TASK_STATE_AUTH_REQUIRED` requests approval or URL-based authorization.
  The status text explains the required action and includes any supplied URL.
  Approval without a URL must be handled through the host's authorization flow.
  When both authorization and information are pending, authorization takes priority.

The adapter never treats an A2A message as tool authorization. There is no
special approval JSON envelope, and sending "approve" does not grant approval.
Configure `agui.WithA2AAuthorizer(authorizer)` (or
`agents.WithA2AAuthorizer(authorizer)` when mounting manually). The host implements
`agents.A2AAuthorizer`:

- `Instructions` returns readable instructions, such as a link to its approval UI.
- `Authorize` waits for a trusted out-of-band decision and returns internal
  resolutions. It must honor context cancellation and authenticate and scope
  the decision to the pending operations, namespace, and caller.

The adapter keeps the A2A task active while awaiting authorization, then resumes
the same thread and publishes the result on the same task. Clients can poll or
subscribe; no follow-up message or private payload is needed. Canceling the task
cancels the authorization wait. Without an authorizer, a run requiring approval
fails with an explanatory status instead of leaving a task waiting indefinitely.
The adapter does not create an approval portal. The upstream SDK currently
rejects new messages while an authorization-waiting execution remains active;
use the host's out-of-band flow for approval or rejection, or `CancelTask` to stop.

Ordinary input is delivered to the configured agent runtime. Mapping an answer
to a pending tool form is the host/runtime's responsibility; the adapter does
not invent a standard form-submission schema or infer tool resolutions from
arbitrary text or JSON. A2A standardizes task continuation, not tool-specific
form or approval payloads.

The A2A context ID maps to the agent thread ID; the history layer resumes
from that thread without requiring a previous run ID or custom run-ID metadata.

## Messages for a task that is still working

A message sent on the `taskId` of a task whose run is still going is taken into
that run, as a user's message joins a busy conversation: the agent reads it at
its next step, and the task's answer covers it. No second task or execution is
made. This is how a caller steers work it started with `returnImmediately`.

- `SendMessage` is answered at once with the task as it stands, still working,
  whether or not the caller asked to wait: poll or subscribe for its end.
- `SendStreamingMessage` is subscribed to the task, and reads its events from
  there on.
- A message that arrives as the run is ending is not lost: the task runs once
  more with it as the next turn before it completes. If the run ended by asking
  for input, the message was not written as the answer: it is kept, and read
  ahead of the answer when that comes.
- The message must name the task's own context, if it names one.
- The message passes the interceptors and capability checks configured with
  `WithA2AHandlerOptions` as any `SendMessage` does; one they refuse joins
  nothing.

A task waiting for authorization has no run going, so a message for it is still
refused by the upstream SDK, as is a message for a task that is over. Steering
reaches runs started by this process, and what it holds is held in memory: with
`a2asrv.WithClusterMode`, a message that lands on another replica than the
task's is answered as the upstream SDK answers it.

## Namespace isolation and persistence

`agui.WithNamespaceResolver` applies to the directory, cards, and all JSON-RPC
operations. A resolver error returns HTTP 403. Without a resolver, the namespace
is `default`. Authentication and access to registered agents remain host-owned,
just as for AG-UI. Client `tenant` fields and metadata cannot select a different
namespace. Task ownership/listing follows the resolved namespace.

An adapter is retained per agent instance and namespace. Defaults use the A2A
SDK's in-memory task store and execution/event queues. This supports lookup,
listing and live subscriptions on one process, but A2A task records do not
survive a restart even when the agent uses a durable runtime. Completed tasks
are retrieved through `GetTask`; subscribing to a terminal task follows the
upstream SDK's terminal-task behavior.

Use `agui.WithA2AHandlerOptions(func(agentName, namespace string)
[]a2asrv.RequestHandlerOption { ... })` to supply A2A persistence, limits, or
`a2asrv.WithClusterMode(...)`. The factory is called once per adapter. Supplied
stores and queues must be isolated by both agent and namespace. Agent execution
continues to use its configured local, Temporal, or Restate runtime.

For manual mounting, `agent.A2A(card, agents.WithA2ANamespace(namespace),
agents.WithA2AHandlerOptions(...))` returns `InvokeHandler` and `AgentCardHandler`.
Retain that adapter across requests. The old unfinished adapter used the v0 SDK;
card imports now come from `github.com/a2aproject/a2a-go/v2/a2a`.

## Calling a remote agent as a sub-agent

The other direction is in `pkg/agents`: an agent can have an agent that runs
somewhere else, and speaks A2A, as a sub-agent. To the model it is a tool like
`agents.NewAgentTool`'s: it sends the remote agent a message and reads its
answer as the tool's result.

```go
support, err := agents.NewRemoteAgent(agents.RemoteAgentOptions{
    Name: "support",
    URL:  "https://support.example.com", // serves /.well-known/agent-card.json
    Headers: func(ctx context.Context, call *agents.ToolCall) (map[string]string, error) {
        return map[string]string{"Authorization": "Bearer " + supportKey, "X-Tenant": call.Namespace}, nil
    },
})

agent := agents.NewAgent(&agents.AgentOptions{
    Name:  "Assistant",
    Tools: []agents.Tool{
        agents.NewRemoteAgentTool("ask_support", "Ask the support agent about the product.", support, agents.SubAgentContextModeIsolated),
    },
})
```

`URL` is the agent's base URL or its card's own URL (one ending in `.json`); the
card is read on the first call and names the endpoint, transport and protocol
version, A2A 1.0 or 0.3 over JSON-RPC or HTTP+JSON. `Endpoint` instead calls an
A2A 1.0 JSON-RPC endpoint without a card. Make a `RemoteAgent` once and keep it.
The same names are in `pkg/agents/tools`.

- **What the remote agent is sent.** The model's message, and the headers
  `Headers` returns. Nothing else of the run crosses: not the conversation, the
  run context, or the caller's request headers. The tool's name and description
  are the host's; the card's text is never shown to the model.
- **Where it is sent.** Only to the configured origin: redirects are not
  followed (unless an `HTTPClient` of the host's sets its own `CheckRedirect`),
  and a card that names an endpoint on another origin is refused unless
  `TrustCardEndpoint` is set. A tenant named by an inbound A2A request is not
  passed on to the remote agent.
- **Conversations.** A call's A2A context ID is derived from the remote agent's
  name, the run's namespace and the calling thread, so each thread keeps one
  conversation with the remote agent and no namespace can name another's. With
  `SubAgentContextModeNone` the model is told a thread ID per conversation and
  passes it back to continue one.
- **Tasks that stop.** `TASK_STATE_INPUT_REQUIRED` does not pause the caller:
  the remote agent's question is the tool's result, and the next call in the
  conversation is sent to the same task as its answer. `TASK_STATE_AUTH_REQUIRED`
  is reported with the remote agent's instructions; the next call sends nothing
  and reports where that task stands, since a message cannot authorize it. It
  does not cancel that task if it runs out of time looking.
  Failed, rejected and cancelled tasks are results too, with what the remote
  agent said.
- **Errors.** A remote agent that cannot be reached, refuses the request, or
  does not answer within `Timeout` (five minutes by default) fails the tool call
  with an error that names the agent and nothing else; the details are logged
  and recorded on the call's `invoke_agent` span. A call that times out, or
  whose run is stopped, cancels the remote task it started once it knows the
  task's ID: a streamed call does as soon as the task is announced, while an
  agent without streaming names its task only in its one response.
- **Answers.** Streamed when the card offers streaming, with the remote agent's
  status messages reported as tool progress. Text and JSON data parts are
  returned; files are named, not fetched. `MaxAnswerBytes` bounds what the model
  is handed.

The tool is an `agents.SubAgentTool`, so the Temporal and Restate runtimes run
a call as they run any sub-agent's: in one long, heartbeating step that is not
retried, since a retry would send the message twice. For agents built from
`agentconfig` configs, put the tool in the Builder's `Tools` catalog and pick it
by name in a config's `tools`.

### In the background

`agents.NewAsyncRemoteAgentTool` takes the same arguments and does not wait for
the remote agent, as `agents.NewAsyncAgentTool` does not for an agent in this
process. The call sends the message, asking the remote agent to return its task
without waiting for it (`returnImmediately`, or `blocking: false` in A2A 0.3),
and answers at once. The run carries on, and the task's answer is delivered to
the calling thread when the task is done: into the run still going, or as a new
run.

```go
agents.NewAsyncRemoteAgentTool("ask_support", "Hand the support agent a long investigation.", support, agents.SubAgentContextModeNone)
```

- **Waiting.** The wait asks the remote agent for its task now and then, and
  reports the task's status messages as progress on the background task's
  stream. It sends nothing else, so a durable runtime can repeat it. A remote
  agent that cannot be reached is tried again for two minutes before the model
  is told the task is out of reach; the next call then looks in on the task,
  delivers its answer if it has one, and waits for it again if it is still
  working.
- **Time.** `Timeout` bounds the call itself. `TaskTimeout` (an hour by
  default) bounds the task from the call that started the wait; one that runs
  out is cancelled, and the model is told so.
- **Steering.** A call made while the conversation's task is still working is
  sent to that task. A remote agent that takes it, as one served by this SDK
  does (see [Messages for a task that is still
  working](#messages-for-a-task-that-is-still-working)), folds it into the work
  under way, and the answer already being waited for covers it. One that
  refuses, as the upstream A2A SDK's handler does, leaves the task as it was,
  and the model is told the message was not taken. Which task a call reaches is
  the conversation's: the calling thread's, or with `SubAgentContextModeNone`
  the one whose thread ID the model passes.
- **Tasks that stop.** A question ends the wait and is delivered as the answer
  would be; the next call answers it and waits again. A task waiting for an
  authorization is reported the same way; the next call sends nothing and
  reports where the task stands: its answer if it has finished since, and a new
  wait if it has gone back to work. A call that finds the task stopped before
  the wait has reported it sends nothing either, and says the task's own
  message is about to arrive.
- **What the run keeps.** A wait records how it left the task in the run's
  state as its result is taken up (`BackgroundResult.StateUpdates`). That is
  how the next call tells a task still being waited for, which it steers, from
  one that has asked, answered, or been given up.
- **Replies with nothing to wait for.** A remote agent that answers with a
  message, or with a task already finished, is answered from directly, as the
  waiting tool would. So is one that does not honor `returnImmediately`: the
  call then waits for it, within `Timeout`.

### As an agent of this process

`hastekit.NewRemoteAgentProxy` builds an agent that stands in for a remote one:
an agent of this process whose every turn is answered by the remote agent. It
goes wherever an agent built here goes: a registry, the AG-UI and A2A routes, a
routine, another agent's `NewAgentTool` or handoff.

```go
support, err := hastekit.NewRemoteAgent(hastekit.RemoteAgentOptions{Name: "support", URL: "https://support.example.com"})
agent, err := hastekit.NewRemoteAgentProxy(support, &hastekit.RemoteAgentProxyConfig{History: history})
err = registry.Register(agent)
```

Its threads, history and streams are kept here, like any agent's; the remote
agent keeps its own side of each conversation, one per thread. Options such as
`hastekit.WithRuntime` apply as they do to `NewAgent`. With `agents.NewAgent`,
build the options with `agents.RemoteAgentProxy(remote, base)`.

The proxy's model is the remote agent. A model call sends it what the user has
said since the agent last answered, in the thread's A2A conversation, and
streams its answer back as the model's, as the remote agent writes it. A client
following the run sees a model answering, with no tool call in between.
`RemoteAgentOptions` apply as they do to a call: the headers, the timeout, the
size of an answer.

- A question the remote agent asks is the answer of the turn, and the user's
  next message goes to the task that asked. A task waiting for an authorization
  says so; the next message looks in on it and is not sent. If the task
  finished in the meantime, the next message gets its answer instead of being
  sent, unless the thread already shows that answer.
- A failure is the answer too: there is no model to make something of an
  error, and the run ends as any run does. A stop cancels the remote task.
- A message that reaches the run while the remote agent works is sent when it
  has answered. To steer a remote agent mid-task, call it with
  `NewAsyncRemoteAgentTool` instead.
- Only the text of a turn is sent.

The remote agent must speak A2A 1.0 and list a conversation's tasks to the
proxy (`tasks/list`). That is how a turn finds the task waiting for its reply,
and how a model call that is tried again, as durable runtimes try a failed one,
finds the message it already sent and waits for that task instead of sending it
twice: the message's ID is derived from the call. A remote agent without
`tasks/list` fails the turn with `agents.ErrRemoteAgentListsNoTasks`. One that
lists tasks only to callers it has authenticated, as a2a-go's task store does,
fails it with `agents.ErrRemoteAgentListsNoTasksForCaller` until
`RemoteAgentOptions.Headers` gives the proxy credentials. Agents served by this
SDK list a namespace's tasks. Neither error is retried.

Under the Temporal runtime a model call may take up to an hour
(`temporal_runtime.ModelCallTimeout`) and heartbeats, so a slow remote agent is
waited for and a dead worker is noticed within seconds; its retries are the
run's. Restate does not bound a model call's step.

`examples/agents/18_a2a_python` runs a proxy, a waiting sub-agent tool and an
outside caller against agents written with the official Python SDK.

Not supported yet: file parts in either direction, and push notifications.

Two limits follow from A2A itself. A message cannot be sent on condition of the
task's state, so one that reaches a remote agent in the instant its task stops
to ask is taken as the answer. And a call whose reply is lost cannot tell
whether its message arrived: it fails, and the model decides whether to send it
again.

