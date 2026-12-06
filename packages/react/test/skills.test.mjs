import test from "node:test";
import assert from "node:assert/strict";
import { ChatController, createAGUITransport } from "../dist/index.js";
import { deferred, transport } from "./helpers.mjs";

// Skills are the agent's: always-on ones first, then the optional ones.
test("skills load from the agent's skills endpoint", async () => {
  const signal = new AbortController().signal;
  const urls = [];
  const client = createAGUITransport({
    headers: { Authorization: "Bearer test" },
    fetch: async (url, init) => {
      urls.push(url);
      assert.equal(init.signal, signal);
      assert.equal(init.headers.get("Authorization"), "Bearer test");
      return Response.json({
        skills: [{ name: "review", description: "Review" }],
        optional: [{ name: "notes", description: "Notes" }],
      });
    },
  });
  const skills = await client.listSkills("My Agent", signal);
  assert.deepEqual(urls, ["/api/agui/agents/My%20Agent/skills"]);
  assert.deepEqual(skills, [
    { name: "review", description: "Review", alwaysOn: true, enabled: true },
    { name: "notes", description: "Notes", alwaysOn: false, enabled: true },
  ]);

  const unknown = createAGUITransport({
    fetch: async () => new Response("404 page not found", { status: 404 }),
  });
  assert.deepEqual(await unknown.listSkills("missing", signal), []);

  const empty = createAGUITransport({
    fetch: async () => Response.json({ skills: null, optional: null }),
  });
  assert.deepEqual(await empty.listSkills("a", signal), []);
});

// The user's choices must survive refresh and reach the outgoing run.
test("skill choices serialize per run", async () => {
  let input;
  let listedFor;
  let listed = [
    { name: "core", description: "", alwaysOn: true, enabled: true },
    { name: "mine", description: "", alwaysOn: false, enabled: true },
    { name: "drafts", description: "", alwaysOn: false, enabled: true },
  ];
  const controller = new ChatController({
    agent: "a",
    createId: () => "id",
    forwardedProps: { tenant: "test" },
    transport: transport({
      listSkills: async (agent) => {
        listedFor = agent;
        return listed;
      },
      stream: async function* (_agent, _thread, value) {
        input = value;
        yield { type: "RUN_FINISHED" };
      },
    }),
  });
  await controller.refreshSkills();
  assert.equal(listedFor, "a");
  controller.setSkillEnabled("drafts", false);
  controller.setSkillEnabled("mine", false);
  controller.setSkillEnabled("mine", true);
  await controller.refreshSkills();
  await controller.sendMessage("hello");
  assert.deepEqual(input.forwardedProps, {
    tenant: "test",
    skills: { disable: ["drafts"] },
  });
  assert.deepEqual(
    controller.getSnapshot().skills.map((skill) => skill.enabled),
    [true, true, false],
  );

  // Always-on skills cannot be turned off.
  assert.throws(() => controller.setSkillEnabled("core", false), /always on/);
  controller.setSkillEnabled("core", true);
  assert.deepEqual(controller.getSnapshot().skillSelection, {
    disable: ["drafts"],
  });

  // A skill the agent no longer has, or one now always on, drops its choice.
  listed = [
    { name: "mine", description: "", alwaysOn: false, enabled: true },
    { name: "drafts", description: "", alwaysOn: true, enabled: true },
  ];
  await controller.refreshSkills();
  assert.deepEqual(controller.getSnapshot().skillSelection, { disable: [] });
  assert.equal(controller.getSnapshot().skills[1].enabled, true);
  controller.setSkillEnabled("mine", false);
  controller.resetSkills();
  assert.equal(controller.getSnapshot().skills[0].enabled, true);
  assert.deepEqual(controller.getSnapshot().skillSelection, { disable: [] });
});

// Late listings cannot overwrite a newer refresh even when a transport ignores cancellation.
test("skill refresh ignores stale responses and isolates errors", async () => {
  const old = deferred();
  let count = 0;
  const skill = (name) => ({
    name,
    description: "",
    alwaysOn: false,
    enabled: true,
  });
  const controller = new ChatController({
    agent: "a",
    transport: transport({
      listSkills: async () => (++count === 1 ? old.promise : [skill("new")]),
    }),
  });
  const pending = controller.refreshSkills();
  await controller.refreshSkills();
  old.resolve([skill("old")]);
  await pending;
  assert.equal(controller.getSnapshot().skills[0].name, "new");
  assert.equal(controller.getSnapshot().loadingSkills, false);

  // Missing optional transport support leaves chat usable with no skills.
  const unsupported = new ChatController({
    agent: "a",
    transport: transport(),
  });
  await unsupported.refreshSkills();
  assert.deepEqual(unsupported.getSnapshot().skills, []);
});
