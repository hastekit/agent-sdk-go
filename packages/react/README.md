# @hastekit/react

Headless React hooks for building a chat UI against HasteKit's AG-UI endpoints.
The package owns conversation selection, sidebar data, paginated messages,
stream assembly, reconnects, stopping, steering, approval resumes, and attachment
uploads. Your application owns markup, styles, routing, and message rendering.
There is no CopilotKit, React DOM, or CSS dependency.

This package is standalone. The embedded `pkg/agui/web` UI has not been migrated.
It is prepared for npm packaging but has not been published to a registry.

## Local development

```sh
cd packages/react
npm ci
npm test
npm run format:check
npm pack
```

Install the resulting tarball into a React application with `npm install
/path/to/hastekit-react-0.1.0.tgz`. React 18.3 and React 19 are supported peer
versions. Build output is ESM with TypeScript declarations; use an ESM-aware
bundler such as Vite or Next.js. Hooks in Next.js belong in a client component.

## Build a chat with one hook

Create the transport once outside the component, or memoize it when its settings
are dynamic. Inline hook options are supported; changing the agent, transport,
group, initial thread, history mode, or watch setting creates a fresh controller.

```tsx
import { useState } from "react";
import { createAGUITransport, useChat } from "@hastekit/react";

// Share transport configuration, but each hook owns its own conversation state.
const transport = createAGUITransport({ baseUrl: "/api/agui" });

export function Chat() {
  // The hook starts loading the sidebar and observes background run changes.
  const chat = useChat({ agent: "assistant", transport });
  const [draft, setDraft] = useState("");

  // Errors are retained in chat.error, so a rejected action does not need a second UI.
  async function submit(event: React.FormEvent) {
    event.preventDefault();
    const text = draft.trim();
    if (!text) return;
    setDraft("");
    await chat.sendMessage(text).catch(() => {});
  }

  // Sidebar rows come from persistence after the server starts a new conversation.
  return (
    <div>
      <aside aria-label="Conversations">
        <button onClick={() => chat.newThread()}>New chat</button>
        {chat.loadingThreads && <p>Loading conversations…</p>}
        {chat.threads.map((thread) => (
          <button
            key={thread.thread_id}
            aria-pressed={chat.threadId === thread.thread_id}
            onClick={() =>
              void chat.selectThread(thread.thread_id).catch(() => {})
            }
          >
            {thread.title || "Untitled conversation"}
          </button>
        ))}
      </aside>

      <main>
        {chat.error && <p role="alert">{chat.error.message}</p>}
        {chat.loadingMessages && <p>Loading messages…</p>}
        {chat.hasOlderMessages && (
          <button
            disabled={chat.loadingOlder}
            onClick={() => void chat.loadOlderMessages().catch(() => {})}
          >
            Load older messages
          </button>
        )}
        {chat.messages.map((message) => (
          <p key={message.id}>
            <strong>{message.role}: </strong>
            {typeof message.content === "string"
              ? message.content
              : "[Attachment]"}
          </p>
        ))}
        {chat.isCompacting && <p>Compacting context…</p>}
        {chat.connection === "reconnecting" && <p>Reconnecting…</p>}
        <form onSubmit={submit}>
          <input
            value={draft}
            onChange={(event) => setDraft(event.target.value)}
          />
          <button disabled={chat.connection !== "idle" || chat.loadingMessages}>
            Send
          </button>
          {chat.isRunning && (
            <button
              type="button"
              disabled={chat.isStopping}
              onClick={() => void chat.stop().catch(() => {})}
            >
              Stop
            </button>
          )}
        </form>
      </main>
    </div>
  );
}
```

Render `message.toolCalls`, `role: "tool"` results, multipart content, and
reasoning messages as appropriate for your product. The example renders plain
text only. The package never injects HTML from messages into the DOM.

## Share sidebar and chat state with context

```tsx
import { ChatProvider, useChatContext } from "@hastekit/react";

// Wrap the common ancestor once to share requests and state across components.
function ChatScreen() {
  return (
    <ChatProvider options={{ agent: "assistant", transport }}>
      <Sidebar />
      <Transcript />
      <Composer />
    </ChatProvider>
  );
}

// Every descendant reads the same controller rather than opening another stream.
function Sidebar() {
  const { threads, newThread } = useChatContext();
  return (
    <button onClick={() => newThread()}>New chat ({threads.length})</button>
  );
}
```

Use either one `useChat` owner or one `ChatProvider` per chat experience. Multiple
independent `useChat` calls intentionally create independent stores. Unmounting
or changing conversations disconnects observation; it does not stop server work.
React StrictMode effect cleanup and remount are supported. No browser globals
are accessed during rendering; network work starts in effects or user actions.

## State and actions

| State                                           | Meaning                                                             |
| ----------------------------------------------- | ------------------------------------------------------------------- |
| `threads`, `loadingThreads`, `threadsSupported` | Sidebar rows and availability; HTTP 501 disables listing            |
| `threadId`, `sessionId`                         | Selected conversation and attachment storage session                |
| `messages`, `loadingMessages`                   | AG-UI messages in chronological order                               |
| `queuedMessageIds`                              | Steered messages the run has not taken in yet                       |
| `hasOlderMessages`, `loadingOlder`              | History pagination status                                           |
| `connection`                                    | `idle`, `connecting`, `streaming`, or `reconnecting`                |
| `isRunning`, `isStopping`                       | Observed execution and pending stop request                         |
| `run`                                           | Outstanding run: AG-UI 1.0 interrupts and pending client tool calls |
| `backgroundTasks`                               | Tasks still in flight (e.g. async sub-agents), across runs/reloads  |
| `isCompacting`                                  | SDK summarization lifecycle                                         |
| `state`                                         | Agent state from snapshots and JSON patches                         |
| `activeThreadIds`                               | Running conversations observed through the run feed                 |
| `error`, `lastEvent`                            | Latest actionable error and raw protocol event                      |

| Action                                  | Behavior                                                          |
| --------------------------------------- | ----------------------------------------------------------------- |
| `newThread()`                           | Allocate a local draft; persist when its first message is sent    |
| `selectThread(id)`                      | Fetch history and attach to the current run with GET              |
| `refreshThreads()`                      | Reload sidebar rows                                               |
| `loadOlderMessages()`                   | Prepend the next page, deduplicated by message ID                 |
| `sendMessage(content, forwardedProps?)` | Display input immediately and POST one turn                       |
| `steer(content)`                        | Send a message into the run in flight; see below                  |
| `resume(entries)`                       | Answer every open interrupt with AG-UI 1.0 `resume` entries       |
| `stop()`                                | POST cancellation to the server and keep reading its final events |
| `disconnect()`                          | Detach browser observation without stopping server work           |
| `connect({ waitForRun? })`              | Join the current run in place, keeping the transcript on screen   |
| `reconnect()`                           | Reload persisted history and replay the current run               |
| `uploadAttachment(file)`                | Upload to the selected session; returns file metadata             |
| `clearError()`                          | Dismiss the current error                                         |

`sendMessage` is rejected while a stream is attached; call `steer` instead, or
disable the composer until `connection === "idle"`. Sidebar rename/delete is not
implemented because the default SDK endpoints do not provide it. Attachment
uploads return metadata; applications choose how to construct multipart message
content. Interrupts are answered with AG-UI 1.0 resume entries
(`resume(entries)`). Pass skill selection or other extensions in `forwardedProps`.

## Follow a background task

Each entry in `backgroundTasks` can be followed with `useBackgroundTask`. A
sub-agent task (one with `agentThreadId`) is followed through the agent's own
thread, so `messages` is its transcript, live while it runs. Any other task is
followed through its own progress stream, so `progress` lists what it reported.

```tsx
const activity = useBackgroundTask(
  open ? { agent: "assistant", transport, threadId, task } : null,
);
// activity.messages, activity.progress, activity.isRunning, activity.error
```

`followBackgroundTask(options, onChange)` does the same outside React and
returns a function that stops following.

## Steer a running agent

`steer(content)` sends a message into the run in flight, for a correction that
should not wait for the run to finish. The run completes the tool calls it is
working on, takes the message in at its next step, and replies on the stream
already open. With no stream attached it is an ordinary `sendMessage`, so a
composer can leave its button enabled and always call `steer`:

```tsx
// Works whether or not the agent is busy; failures are retained in chat.error.
await chat.steer(text).catch(() => {});
```

The message appears in `messages` at once and stays last, with its ID in
`queuedMessageIds`, until the run announces taking it in. Work the run finishes
first lands ahead of it, which is the order history will show. Use
`queuedMessageIds` to mark those messages as queued if that suits your UI.

A queued message is not always taken in:

| What happens                  | Result                                                     |
| ----------------------------- | ---------------------------------------------------------- |
| The request fails             | Removed and surfaced in `error`; `steer` rejects           |
| The run finishes without it   | Sent again as the next turn, and that run is followed      |
| The run pauses on an approval | Stays queued, and is taken in when the run resumes         |
| `stop()` or the run fails     | Removed, so no new run starts after the user asked to stop |

`steer` takes no `forwardedProps`, because a run already going ignores them.
Custom transports implement `ChatTransport.steer`, resolving `true` when a run
took the message and `false` when it started one; without it `steer` rejects
while a stream is attached.

## Reconnect behavior

The initial send uses POST exactly once, including when a network failure makes
its outcome uncertain. Retries attach with GET and `Last-Event-ID`; complete
frames alone advance the cursor. Duplicate event IDs are discarded. Cursors are
kept only for the active connection: a browser reload restores history and
replays the run instead of mixing a persisted cursor with an incomplete state.

EOF before `RUN_FINISHED` or `RUN_ERROR` triggers reconnection. Defaults are a
45-second idle watchdog, eight consecutive retries, and exponential backoff
starting at 500 ms and capped at 10 seconds. Accepted events reset the retry
count. A missing replay stream reloads persisted history. Authentication and
other non-retryable HTTP errors are surfaced immediately. A stop request failing
never silently pretends the server run was cancelled.

Both current-run events and the optional `/runs` long-poll feed refresh sidebar
rows. Disable `watchRuns` for backends without that endpoint; HTTP 501 also
terminates the feed. A run the feed announces for the open conversation (another
tab, a routine, a spawned agent reporting back) is joined in place; history is
reloaded only when that run left nothing to replay. An application running its
own feed joins with `connect({ waitForRun: true })`, not `reconnect()`, which
clears the transcript while history loads. The server resolves authentication and namespace; the client
does not accept a namespace override. `groupId` filters the sidebar, while the
SDK currently creates ordinary new runs in its default group.

## Configure authentication or another backend

```ts
// Resolve credentials for every request, including stream reconnects.
const transport = createAGUITransport({
  baseUrl: "https://example.com/api/agui",
  credentials: "include",
  headers: async () => ({ Authorization: `Bearer ${await getAccessToken()}` }),
  pageSize: 50,
  maxRetries: 8,
});
```

Provide `fetch` for instrumentation or custom request handling. Cross-origin
servers must permit your origin, auth headers, and `Last-Event-ID` through CORS.
Use an absolute `baseUrl` for non-browser fetch implementations. Each concurrent
SSR request must own its controller and authentication configuration.

Implement `ChatTransport` for another backend. The React hooks depend only on
that interface, not URL conventions. `ChatController` is exported for direct
non-React integration and deterministic testing. Its `mount()` returns cleanup;
its `subscribe()` and `getSnapshot()` follow the external-store contract.

Use `onEvent` for custom tool progress, generated-file notifications, background
tasks, or other application extensions. The reducer handles text, reasoning
text, tool calls/results, message snapshots, state snapshots/deltas, lifecycle,
input echoes, approvals, and compaction. Unhandled protocol events are retained
in `lastEvent` and delivered to `onEvent` without changing the transcript.

## Skills

The client loads the agent's skills from `GET /agents/{agent}/skills` on mount.
Skills are configured on the server and read-only here: the client lists them
and lets the user turn optional ones off for runs, nothing more. Each entry has
a name, description, `alwaysOn` flag, and effective `enabled` state. Always-on
skills (built in, or picked by the agent's config) are always enabled, and
`setSkillEnabled` refuses to turn them off; the agent's other skills are on
unless turned off. Use `loadingSkills`, `skillsError`, and `refreshSkills()` for
the picker lifecycle. An agent without skills returns an empty list, a listing
failure does not prevent chatting, and custom transports may omit `listSkills`.

```tsx
const chat = useChatContext();

// Let users turn off the agent's optional skills for this conversation's runs.
return chat.skills.map((skill) => (
  <label key={skill.name}>
    <input
      type="checkbox"
      checked={skill.enabled}
      disabled={skill.alwaysOn}
      onChange={(event) =>
        chat.setSkillEnabled(skill.name, event.target.checked)
      }
    />
    {skill.name}
  </label>
));
```

Selections apply to subsequent sends and resumes in this controller, including
new conversations. They do not alter an active run or server configuration, and
are not persisted across page reloads. `resetSkills()` turns every skill back on.
Refresh keeps choices for optional skills that still exist and drops the rest.

The client sends turned-off skills as `forwardedProps.skills` with a `disable`
array. Unrelated forwarded properties are preserved.
Explicit per-message forwarded properties take precedence, so a caller can use
`sendMessage("Review this", { skills: { disable: ["drafts"] } })`
for a single run without changing the picker's selection. If no picker overrides
exist, configured `forwardedProps.skills` is passed through unchanged; the picker
reflects the agent's defaults, not manually supplied forwarded properties.

## Client tools

Client tools run in the browser, such as reading the page or asking for the
user's time zone. Pass them as `clientTools`; their definitions are sent with
every run this client starts, and the model can call them like any other tool.

```tsx
const chat = useChat({
  agent: "Assistant",
  transport,
  clientTools: [
    {
      name: "get_selection",
      description: "Read the text the user has selected on the page.",
      parameters: { type: "object", properties: {} },
      handler: () => window.getSelection()?.toString() ?? "",
    },
  ],
});
```

A handler's return value is the tool's result: a string as text, anything else
as JSON, and a thrown error as `Error: …`. In a run this client starts, a
handler runs as soon as its call has streamed in, and its result is sent as a
tool message at once, whatever the run is doing by then: a run waiting for it
(30 seconds by default) takes it and carries on, and a run that has paused on
the call resumes with it. Either way the app does nothing extra.

A run this client did not start — one it rejoined after a reload, or one its
turn folded into — may replay calls that were already answered, so handlers do
not run as it streams. Instead, calls to this client's tools that are still
unanswered when such a run ends are answered then, and so are the calls a
conversation is paused on when it is opened. Each call's handler runs at most
once per conversation, and each call resumes the conversation at most once.
Server-side tools win name collisions. A custom transport needs
`sendToolResults` for results to reach a run while it waits; without it they
are sent when the run has paused.

## MCP servers

When the server has an MCP client, the client loads its MCP servers from
`GET /mcp` on mount. The list is not scoped to an agent. A server marked
`alwaysOn` cannot be turned off; any other is on unless turned off. Use `mcpServers`, `loadingMCPServers`, `mcpServersError`, and
`refreshMCPServers()` for the list. A server without an MCP client returns an
empty list, and custom transports may omit `transport.mcp`.

```tsx
const chat = useChatContext();

return chat.mcpServers.map((server) => (
  <div key={server.name}>
    <label>
      <input
        type="checkbox"
        checked={server.enabled}
        disabled={server.alwaysOn}
        onChange={(event) =>
          chat.setMCPServerEnabled(server.name, event.target.checked)
        }
      />
      {server.name}
    </label>
    {server.connected === false && (
      <a href={chat.mcpConnectUrl(server.name)} target="_blank">
        Connect
      </a>
    )}
  </div>
));
```

The app decides which servers there are; the package only lists them. For a
server that signs in with OAuth, open `mcpConnectUrl(name)` in a new tab;
`connected` reports whether the user has. `mcpCallbackUrl(name)` is the callback
route to register with the provider.

The client sends turned-off servers as `forwardedProps.mcp` with a `disable`
array, like skills. `resetMCPServers()` turns every server back on.

## Routines

`useRoutines({ transport })` manages scheduled work independently of a chat
provider. Memoize the transport as with `useChat`. The hook loads `routines` and
eligible `agents`, exposes `loading`, `busy`, and `error`, and provides `refresh`,
`create`, `update`, `delete`, `setEnabled`, and `runNow` actions. Mutations update
the local list from the server response and reject overlapping operations.
Errors are exposed in state and rejected to the caller. Writes are never retried.

```tsx
const transport = useMemo(
  () => createAGUITransport({ baseUrl: "/api/agui" }),
  [],
);
const routines = useRoutines({ transport });

// Create a recurring instruction using an eligible agent from routines.agents.
await routines.create({
  name: "Morning summary",
  agent: "Root_Agent",
  instruction: "Summarize today's priorities.",
  schedule: { cron: "0 9 * * 1-5", timezone: "Asia/Kolkata" },
});

// One-time routines instead use schedule: { at: "2027-01-01T09:00:00+05:30" }.
await routines.setEnabled(routineId, true);
const queuedRun = await routines.runNow(routineId);
```

Pass `false` to `setEnabled` to pause a routine. A successful `runNow` means queued,
not completed. The server
must have a running scheduler for manual runs and status queries.

`transport.routines` also provides `get(id)`, `status(id)`, and `threads(id)`.
Every transport method accepts an optional final `AbortSignal` and uses the same
credentials and rotating headers as chat. Routine history returns chat `Thread`
objects: open one with its `agent_name` (falling back to the routine's agent),
`initialThreadId: thread.thread_id`, and `groupId: routine.id` in `useChat` or
`ChatProvider`. This preserves the original agent attribution after routine edits.

The server must enable `agui.WithRoutines`. Missing endpoints and scheduler errors
are surfaced instead of treated as an empty list. Custom chat transports can
implement the optional `RoutineTransport` interface at `transport.routines`.
The hook does not poll automatically; refresh lists and status when appropriate
for your application.

### Live routine conversations

`useRoutineThreads({ transport, routineId, agent })` exposes `threads`, `loading`,
`error`, and `refresh()`. It loads occurrence history and watches lifecycle events
for the routine's agent (plus agents attributed to existing occurrences). Matching
run-start and run-finish notifications automatically refresh the list. Cleanup
cancels history requests and watchers. For transports or servers without run-feed
support, it falls back to refreshing every five seconds.

## Publishing to npm

`.github/workflows/react-publish.yml` publishes `@hastekit/react` on a pushed
`react-v<version>` tag. The tag determines the published npm version; you do not
need to bump `package.json` before tagging. The workflow validates the tag, tests
React 18 and 19, updates both manifests in the release workspace, builds through
`npm pack`, and publishes with public access and provenance. Stable versions use
`latest`; prereleases use `next`. The source commit is not modified.

Configure an npm trusted publisher for `@hastekit/react` with GitHub owner
`hastekit`, repository `agent-sdk-go`, and workflow `react-publish.yml` (no
environment). See [npm trusted publishing](https://docs.npmjs.com/trusted-publishers/).
For the initial publication, or token-based publishing, configure the repository
secret `NPM_TOKEN` with a granular npm token authorized to publish `@hastekit/react`
and suitable for unattended publishing. Remove the token after trusted publishing
is configured if you choose that authentication method.

```sh
# Tag the committed source you want to publish from the repository root.
git tag react-v0.0.2
git push origin react-v0.0.2
```

The workflow can also be dispatched manually against an existing `react-v<version>`
tag. Dispatching against a branch fails validation. Already published npm versions
cannot be overwritten; use a new release tag for each new version. The tag must
point to a commit containing this workflow; rerunning an older failed job still
uses the workflow from its original commit.
