import test from "node:test";
import assert from "node:assert/strict";
import { ChatController, createAGUITransport } from "../dist/index.js";
import { transport } from "./helpers.mjs";

// Listing reuses chat credentials; OAuth URLs encode server names.
test("MCP transport lists servers and builds OAuth URLs", async () => {
  const requests = [];
  const client = createAGUITransport({
    baseUrl: "https://app.example/api/agui",
    headers: { Authorization: "Bearer test" },
    fetch: async (url, init) => {
      requests.push([init.method ?? "GET", url, init.body ?? null]);
      assert.equal(init.headers.get("Authorization"), "Bearer test");
      if (url.endsWith("/mcp"))
        return Response.json([
          { name: "docs", readOnly: true, oauth: false },
          {
            name: "mail",
            namespace: "alice",
            readOnly: false,
            oauth: true,
            connected: false,
          },
        ]);
      return new Response(null, { status: 204 });
    },
  });
  const listed = await client.mcp.list();
  assert.deepEqual(
    listed.map((server) => server.name),
    ["docs", "mail"],
  );
  assert.deepEqual(requests, [
    ["GET", "https://app.example/api/agui/mcp", null],
  ]);
  assert.equal(client.mcp.save, undefined, "the app manages its servers");
  assert.equal(
    client.mcp.connectUrl("my mail"),
    "https://app.example/api/agui/mcp/my%20mail/connect",
  );
  assert.equal(
    client.mcp.connectUrl("mail"),
    "https://app.example/api/agui/mcp/mail/connect",
  );
  assert.equal(
    client.mcp.callbackUrl("mail"),
    "https://app.example/api/agui/mcp/mail/callback",
  );

  // A server without an MCP store has no servers rather than an error.
  const withoutStore = createAGUITransport({
    fetch: async () => new Response("404 page not found", { status: 404 }),
  });
  assert.deepEqual(await withoutStore.mcp.list(), []);
});

// Always-on servers stay on, and the user's choices reach the run.
test("MCP choices respect always-on servers and serialize per run", async () => {
  let input;
  let servers = [
    { name: "docs", readOnly: true, alwaysOn: true, oauth: false },
    {
      name: "mail",
      namespace: "alice",
      readOnly: false,
      alwaysOn: false,
      oauth: true,
      connected: false,
    },
    {
      name: "notes",
      readOnly: true,
      alwaysOn: false,
      oauth: false,
    },
  ];
  const controller = new ChatController({
    agent: "a",
    createId: () => "id",
    transport: transport({
      mcp: {
        list: async () => servers,
        connectUrl: (name) => `/mcp/${name}/connect`,
        callbackUrl: (name) => `https://app.example/mcp/${name}/callback`,
      },
      stream: async function* (_agent, _thread, value) {
        input = value;
        yield { type: "RUN_FINISHED" };
      },
    }),
  });
  await controller.refreshMCPServers();
  assert.throws(
    () => controller.setMCPServerEnabled("docs", false),
    /always on/,
  );
  controller.setMCPServerEnabled("notes", false);
  controller.setMCPServerEnabled("mail", false);
  controller.setMCPServerEnabled("mail", true);
  await controller.sendMessage("hello");
  assert.deepEqual(input.forwardedProps, { mcp: { disable: ["notes"] } });
  assert.deepEqual(
    controller.getSnapshot().mcpServers.map((server) => server.enabled),
    [true, true, false],
  );
  assert.equal(controller.mcpConnectUrl("mail"), "/mcp/mail/connect");
  assert.equal(
    controller.mcpCallbackUrl("mail"),
    "https://app.example/mcp/mail/callback",
  );

  // Refreshing drops the choice for a server the app no longer has.
  servers = servers.filter((server) => server.name !== "notes");
  await controller.refreshMCPServers();
  assert.deepEqual(controller.getSnapshot().mcpSelection, { disable: [] });
  controller.setMCPServerEnabled("mail", false);
  controller.resetMCPServers();
  assert.ok(
    controller.getSnapshot().mcpServers.every((server) => server.enabled),
  );

  // Custom transports may omit MCP entirely.
  const unsupported = new ChatController({
    agent: "a",
    transport: transport(),
  });
  await unsupported.refreshMCPServers();
  assert.deepEqual(unsupported.getSnapshot().mcpServers, []);
  assert.equal(unsupported.saveMCPServer, undefined);
});
