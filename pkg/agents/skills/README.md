# Skills

A skill is a folder holding a `SKILL.md` and any other files its instructions
point to. `SKILL.md` must start with YAML frontmatter that names and describes
the skill; other frontmatter fields are ignored. An agent lists names and
descriptions, then reads `SKILL.md` and whatever files it points at, one at a
time.

## Store and client

Two interfaces split the work:

- **`skills.Store`** holds skills: `ListSkills(ctx, namespace, runContext)`
  lists them, `ReadSkill(ctx, namespace, runContext, name, file)` reads one
  file (an empty `file` means the instructions, `SKILL.md` without its
  frontmatter). This package's `FSStore` is one; a host with its own storage
  implements another.
- **`agents.SkillClient`** is what the agent takes (`AgentOptions.SkillClient`):
  it lists the catalog, `GetSkillTools` hands out the run's skill tools, and
  `GetSkillHint` says how to read them; the prompt shows that hint above the
  skill list. The agent knows no skill tool by name. `pkg/agents` defines only
  this interface; `skills.NewClient(store)` builds one over any store, handing
  out `read_skill` (`skills.ReadSkillToolName`) and a hint naming it. The
  Temporal and Restate runtimes wrap the agent's client, as they wrap its MCP
  client: they run listings as activities or journaled steps, and run the
  client's own tools inside one for each call. So `GetSkillTools` and
  `GetSkillHint` only build values and do no I/O.

## One folder of skills

`skills.NewDirStore(dir)` serves one folder, one folder per skill:

```text
skills/
├── release-review/
│   ├── SKILL.md
│   └── references/check.md
└── writing/
    └── SKILL.md
```

`skills.NewFSStore(fsys)` serves any `fs.FS` laid out the same way, such as an
`embed.FS` compiled into the binary:

```go
//go:embed skills
var embedded embed.FS

files, err := fs.Sub(embedded, "skills")
if err != nil { return err }
store, err := skills.NewFSStore(files)
```

A store is a static catalog: every namespace sees the same skills, and each is
on unless a run disables it with `Input.Skills.Disable`. A skill's folder name
must equal the `name` in its `SKILL.md`. Folders whose names start with `.` and
plain files at the top are skipped; any other folder that is not a valid skill
fails the listing, since the folder is the developer's. A folder store reads
the folder on every call, so skills added or removed on disk appear on the next
run without rebuilding the agent. Reads cannot leave the folder, symlinks
included.

```go
store, err := skills.NewDirStore("./skills")
if err != nil { return err }

agent, err := hastekit.NewAgent(&hastekit.AgentConfig{
    Name:        "Assistant",
    LLM:         model,
    SkillClient: skills.NewClient(store),
    Instruction: hastekit.NewPrompt("Use the relevant skills.",
        prompts.WithResolver(prompts.DefaultResolvers()...)),
})
if err != nil { return err }
```

The agent builds the prompt metadata and one `read_skill` tool for the run's
enabled skills. A request with no `file` returns the instructions without the
frontmatter; `file: "SKILL.md"` returns the original document. Any other file
of an enabled skill is read as stored, by its path. Nothing lists a skill's
files for the model, so `SKILL.md` should name the ones worth reading.

## Sandboxes

The SDK never puts skills into a sandbox: bake the folder into the sandbox
image or mount it yourself. Then tell the store where it is with
`skills.WithMountPath`, and each skill is listed at its `SKILL.md` there; the
prompt shows that path as the skill's `<location>`, so the agent can open
skills with its own tools, such as bash, as well as with `read_skill`:

```go
store, err := skills.NewDirStore("./skills", skills.WithMountPath("/skills"))
// release-review is listed at /skills/release-review/SKILL.md
```

The mount path must be absolute. Without the option, skills have no location
and the agent reads them with `read_skill` alone.

## Embedded UI

The embedded UI's composer **+ → Skills** menu lists the current agent's
skills from `GET /api/agui/agents/{agent}/skills` and lets the user turn the
optional ones off for the next runs, remembering choices per browser. Skills a
store marks `AlwaysOn` are shown but cannot be turned off. Runs carry the
choice as `forwardedProps.skills: { disable: [...] }`.

The UI and the HTTP API never upload, edit or delete skills: change the folder,
or the storage behind your own `skills.Store`.

## Your own storage

A host that keeps skills per namespace, takes uploads, or stores them anywhere
but a folder implements `skills.Store` over its own storage:

- `ListSkills` returns the namespace's catalog with unique names. Mark the
  skills runs may not turn off `AlwaysOn`, and set `FileLocation` where the
  agent's sandbox has a skill.
- `ReadSkill` reads one file of a listed skill. `skills.Instructions` strips
  the frontmatter for an empty `file`, and `skills.ParseMetadata` reads a
  `SKILL.md`'s name and description, so the host reads skills the way `FSStore`
  does. Return `skills.ErrNotFound` and `skills.ErrFileNotFound` for missing
  skills and files.

The agent takes `skills.NewClient(store)`. The host serves its own routes
for users to manage those skills. Durable runtimes wrap the agent's client, so
a host's store runs under Temporal or Restate unchanged.

## Namespaces

An agent run passes `Input.Namespace` explicitly to listing and reading.
`ForwardedProps` and `AppState` are application data; a key named `Namespace`
in them has no special meaning. `FSStore` ignores both.

New runs refresh the catalog. An active run's enabled names stay fixed; content
reads see the latest files. Removing a skill makes later reads fail; it does
not erase previously read text from conversation history.
