# Dynamic skills

From the repository root:

```sh
OPENAI_API_KEY=... go run ./examples/agents/15_dynamic_skills
OPENAI_API_KEY=... go run ./examples/agents/15_dynamic_skills -serve
```

The agent's skill store reads one folder, [`skills/`](skills), one folder per
skill (pass `-skills /path` to use another). Every namespace sees the same
skills, and each is on unless the run turns it off. `skills.NewFSStore` reads an
`embed.FS` the same way, for skills compiled into the binary.

In the embedded UI at http://localhost:8080, the composer's **+ → Skills** menu
lists the agent's skills and lets the user switch any off for the next run.
Skills are not uploaded or edited through the UI or the API: change the folder.
A host that keeps skills per namespace, or wants uploads, implements
`skills.Store` over its own storage and serves its own upload routes. See
[skills](../../../pkg/agents/skills/README.md).

Disable skills with `Input.Skills.Disable`, using names such as `writing`.
Unknown names are ignored, allowing handoffs between agents with different
catalogs. A store can mark a skill `AlwaysOn`; naming it has no effect.

The agent lists skills once when entering its loop. Only enabled metadata enters
the prompt. A single `read_skill` tool checks the run's enabled catalog and reads
any file of an enabled skill by its path; an empty `file` reads the
instructions. Use the prompt's `ResolveSkills` resolver (included in
`DefaultResolvers`) to advertise skills.

The catalog is a per-run snapshot, but content is read on demand. A failed listing fails the run.
Selection is not persisted in conversation history: resend it for every new turn
or approval resume. The embedded UI remembers choices once per browser, for
every agent. Background follow-up runs inherit the originating selection.

Temporal runs listing and reads as activities; Restate journals them as run
steps. The catalog can change without rebuilding the agent or re-registering
workers.

For custom AG-UI clients:

- `GET /api/agui/agents/{agent}/skills` lists the agent's skills: `skills` are
  always on, `optional` may be turned off.
- Send `forwardedProps.skills: { disable: ["writing"] }` on runs and approval
  resumes. Always-on skills stay on server-side, so naming one has no effect.
- The run endpoint maps the request's `forwardedProps` to the run's
  `ForwardedProps`, its `state` to `AppState`, and its `context` to the turn's
  `Context`. Use a server-controlled principal and namespace for tenant access.

Skill selection controls instruction availability. It does not grant or revoke
tool permissions, and it cannot erase skill text already stored in conversation history.
