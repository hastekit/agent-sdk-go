import test from "node:test";
import assert from "node:assert/strict";
import { createAGUITransport, followBackgroundTask } from "../dist/index.js";
import { page, response, transport, until } from "./helpers.mjs";

const progress = (sequence, message) =>
  `data: ${JSON.stringify({
    type: "CUSTOM",
    name: "hastekit.tool_progress",
    value: {
      toolCallId: "call-1",
      progress: sequence,
      total: 2,
      message,
      sequence,
    },
  })}\n\n`;

test("streamTask reads the task's own stream and ends with it", async () => {
  const urls = [];
  const t = createAGUITransport({
    baseUrl: "/api",
    fetch: async (url) => {
      urls.push(String(url));
      return response(progress(1, "half"), progress(2, "all"));
    },
  });
  const events = [];
  for await (const event of t.streamTask(
    "Agent",
    "thread 1",
    "task/1",
    new AbortController().signal,
  ))
    events.push(event);
  assert.deepEqual(urls, [
    "/api/agents/Agent/threads/thread%201/tasks/task%2F1/stream",
  ]);
  assert.deepEqual(
    events.map((event) => event.value.message),
    ["half", "all"],
  );
});

test("streamTask ends at once when the task has nothing to follow", async () => {
  const t = createAGUITransport({
    fetch: async () => new Response(null, { status: 204 }),
  });
  const events = [];
  for await (const event of t.streamTask(
    "Agent",
    "thread",
    "task",
    new AbortController().signal,
  ))
    events.push(event);
  assert.deepEqual(events, []);
});

test("a task's progress is collected once per sequence", async () => {
  let latest;
  const stop = followBackgroundTask(
    {
      agent: "Agent",
      threadId: "thread",
      task: { taskId: "task-1", toolName: "index" },
      transport: transport({
        streamTask: async function* () {
          for (const [sequence, message] of [
            [1, "half"],
            [2, "all"],
            [1, "half"],
          ])
            yield {
              type: "CUSTOM",
              name: "hastekit.tool_progress",
              value: { progress: sequence, total: 2, message, sequence },
            };
        },
      }),
    },
    (activity) => (latest = activity),
  );
  await until(() => latest && !latest.isRunning);
  assert.deepEqual(
    latest.progress.map((p) => [p.sequence, p.message]),
    [
      [1, "half"],
      [2, "all"],
    ],
  );
  assert.equal(latest.error, null);
  stop();
});

test("a sub-agent task is followed through the agent's own thread", async () => {
  const loaded = [];
  let latest;
  const stop = followBackgroundTask(
    {
      agent: "Agent",
      threadId: "parent",
      task: {
        taskId: "task-1",
        toolName: "spawn_self",
        agentThreadId: "child",
      },
      transport: transport({
        listThreads: async () => assert.fail("threads are not listed"),
        loadMessages: async (_agent, thread) => {
          loaded.push(thread);
          return page([{ id: "m1", role: "assistant", content: "digging" }]);
        },
      }),
    },
    (activity) => (latest = activity),
  );
  await until(() => latest?.messages.length === 1);
  assert.deepEqual(loaded, ["child"]);
  assert.equal(latest.messages[0].content, "digging");
  assert.deepEqual(latest.progress, []);
  stop();
});
