// Thin client for the app's own endpoints served by pkg/agui: agents,
// threads, agents' skills, routines and MCP servers. Everything the chat itself needs
// (runs, history, the run feed) comes from @hastekit/copilotkit. Everything is
// same-origin (the Go server serves both this UI and the API), so no auth
// headers or base URL config is needed. The embedded UI sends no namespace
// overrides: without a server resolver, every endpoint uses "default".

const API = "/api/agui";

export interface ThreadInfo {
  group_id?: string;
  agent_name?: string;
  thread_id: string;
  conversation_id: string;
  namespace: string;
  title: string;
  message_count: number;
  created_at: string;
  updated_at: string;
}

// fetchAgents returns the registered agent names along with whether the
// server wants the client's whole message list posted on every run. It
// normally doesn't — the agent loads the thread itself — so the default
// on an older server that omits the field is the cheap one.
export async function fetchAgents(): Promise<{
  agents: string[];
  fullHistory: boolean;
  attachmentsEnabled: boolean;
  mcpStoreEnabled: boolean;
  routinesEnabled: boolean;
  agentConfigsEnabled: boolean;
}> {
  const r = await fetch(`${API}/agents`);
  if (!r.ok) throw new Error(`agents → ${r.status}`);
  const body = await r.json();
  return { routinesEnabled: body.routines === true, agents: body.agents ?? [], fullHistory: body.full_history === true, attachmentsEnabled: body.attachments === true, mcpStoreEnabled: body.mcp_store === true, agentConfigsEnabled: body.agent_configs === true };
}

// An agent the user creates: plain data the server builds into an agent, with
// tools, skills and connectors picked from what the server offers (see
// fetchAgentChoices). Mirrors agentconfig.Config.
export interface AgentConfig {
  name: string;
  description?: string;
  model: string;
  parameters?: { temperature?: number; max_output_tokens?: number };
  instruction?: string;
  max_loops?: number;
  output?: Record<string, unknown>;
  skills?: string[];
  // Connector name → the tools to keep; an empty or missing include keeps them all.
  mcp?: Record<string, { include?: string[]; exclude?: string[] }>;
  tools?: string[];
  handoffs?: { name: string; description?: string }[];
  sticky_handoff?: boolean;
  // Agents this one calls as tools, keeping the conversation. "Isolated", the
  // default, keeps one conversation with each per chat; "None" lets the model
  // pick which to continue.
  sub_agents?: { name: string; description?: string; context_mode?: "Isolated" | "None" }[];
}

export interface AgentChoice {
  name: string;
  description?: string;
  // The developer's: an always-on skill, a global connector, or a built-in agent.
  builtIn?: boolean;
}

export interface AgentChoices {
  models: string[];
  tools: AgentChoice[];
  skills: AgentChoice[];
  connectors: AgentChoice[];
  agents: AgentChoice[];
}

async function agentConfigError(r: Response): Promise<Error> {
  const body = await r.json().catch(() => ({}));
  return new Error(body.error || `Agent request failed (${r.status})`);
}

// The user's own agents. Built-in agents are the server's and never listed here.
export async function fetchAgentConfigs(): Promise<AgentConfig[]> {
  const configs: AgentConfig[] = [];
  const seen = new Set<string>();
  let cursor = "";
  for (;;) {
    const r = await fetch(`${API}/agent-configs?limit=200&cursor=${encodeURIComponent(cursor)}`);
    if (!r.ok) throw await agentConfigError(r);
    const page: { agents?: AgentConfig[]; nextCursor?: string } = await r.json();
    configs.push(...(page.agents ?? []));
    if (!page.nextCursor) return configs;
    if (seen.has(page.nextCursor)) throw new Error("agents → repeated pagination cursor");
    seen.add(page.nextCursor);
    cursor = page.nextCursor;
  }
}

export async function fetchAgentChoices(): Promise<AgentChoices> {
  const r = await fetch(`${API}/agent-choices`);
  if (!r.ok) throw await agentConfigError(r);
  const body = await r.json();
  return { models: body.models ?? [], tools: body.tools ?? [], skills: body.skills ?? [], connectors: body.connectors ?? [], agents: body.agents ?? [] };
}

// Creates or replaces the agent. The server checks the model, tools and name.
export async function saveAgentConfig(config: AgentConfig): Promise<AgentConfig> {
  const r = await fetch(`${API}/agent-configs/${encodeURIComponent(config.name)}`, {
    method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(config),
  });
  if (!r.ok) throw await agentConfigError(r);
  return r.json();
}

export async function deleteAgentConfig(name: string): Promise<void> {
  const r = await fetch(`${API}/agent-configs/${encodeURIComponent(name)}`, { method: "DELETE" });
  if (!r.ok) throw await agentConfigError(r);
}

// fetchThreads returns supported=false when the agent's persistence
// adapter can't enumerate threads (the endpoint answers 501), so the
// caller can hide the conversation picker.
export async function fetchThreads(
  agent: string,
  groupId = "default"
): Promise<{ supported: boolean; threads: ThreadInfo[] }> {
  const r = await fetch(`${API}/agents/${encodeURIComponent(agent)}/threads?${new URLSearchParams({ group_id: groupId })}`);
  if (r.status === 501) return { supported: false, threads: [] };
  if (!r.ok) throw new Error(`threads → ${r.status}`);
  return { supported: true, threads: (await r.json()).threads ?? [] };
}

export function relativeTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  const diff = Date.now() - d.getTime();
  const min = 60_000,
    hr = 3_600_000,
    day = 86_400_000;
  if (diff < min) return "just now";
  if (diff < hr) return `${Math.floor(diff / min)}m ago`;
  if (diff < day) return `${Math.floor(diff / hr)}h ago`;
  if (diff < 7 * day) return `${Math.floor(diff / day)}d ago`;
  return d.toLocaleDateString();
}

export interface UploadedAttachment {
  file_id: string;
  url: string;
  filename: string;
  mediaType: string;
  size: number;
}

export async function uploadAttachment(file: File, sessionId: string): Promise<UploadedAttachment> {
  if (file.size > 20 * 1024 * 1024) throw new Error("Files must be 20 MiB or smaller.");
  const body = new FormData(); body.append("file", file);
  body.append("session_id", sessionId);
  const response = await fetch(`${API}/attachments`, { method: "POST", body });
  if (!response.ok) throw new Error(`Upload failed (${response.status}). Please try again.`);
  return response.json();
}

// One of an agent's skills.
export interface SkillInfo {
  name: string;
  description: string;
}

// The agent's skills: alwaysOn ones — built in, or picked by its config — can't
// be turned off; optional ones are on unless a run turns them off (see
// HastekitAgent.skillSelection). An unknown agent has none.
export async function fetchAgentSkills(agentName: string): Promise<{ alwaysOn: SkillInfo[]; optional: SkillInfo[] }> {
  const r = await fetch(`${API}/agents/${encodeURIComponent(agentName)}/skills`);
  if (r.status === 404) return { alwaysOn: [], optional: [] };
  if (!r.ok) throw new Error(`agent skills → ${r.status}`);
  const body: { skills?: SkillInfo[] | null; optional?: SkillInfo[] | null } = await r.json();
  return { alwaysOn: body.skills ?? [], optional: body.optional ?? [] };
}

// One of an agent's own MCP servers: always on — built in, or picked by the
// agent's config — or the user's, on unless a run turns it off.
export interface AgentServer {
  name: string;
  always_on: boolean;
}

// The agent's own MCP servers, or null when the server cannot say (an older
// server, or an agent whose client cannot list them): then every server the
// MCP library lists applies, built-in ones always on.
export async function fetchAgentServers(agentName: string): Promise<AgentServer[] | null> {
  const r = await fetch(`${API}/agents/${encodeURIComponent(agentName)}/mcp`);
  if (r.status === 404) return null;
  if (!r.ok) throw new Error(`agent MCP servers → ${r.status}`);
  const body: { servers?: AgentServer[] | null } = await r.json();
  return body.servers ?? null;
}
export interface RoutineDefinition {
  name: string;
  agent: string;
  instruction: string;
  schedule: { at?: string; cron?: string; timezone?: string };
}
export interface Routine extends RoutineDefinition {
  id: string;
  enabled: boolean;
}
async function routineRequest(path = "", init?: RequestInit): Promise<any> {
  const response = await fetch(`${API}/routines${path}`, init);
  if (!response.ok) {
    const body = await response.json().catch(() => ({}));
    throw new Error(body.error || `Routines request failed (${response.status})`);
  }
  return response.json();
}
export async function fetchRoutines(): Promise<Routine[]> {
  return (await routineRequest()) ?? [];
}
export async function fetchRoutineAgents(): Promise<string[]> {
  return (await routineRequest("/agents")) ?? [];
}
export async function createRoutine(definition: RoutineDefinition): Promise<Routine> {
  return routineRequest("", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(definition) });
}
export async function setRoutineEnabled(id: string, enabled: boolean): Promise<Routine> {
  return routineRequest(`/${encodeURIComponent(id)}/${enabled ? "resume" : "pause"}`, { method: "POST" });
}

export async function fetchRoutineThreads(id: string): Promise<ThreadInfo[]> {
  const body = await routineRequest(`/${encodeURIComponent(id)}/threads`);
  return body.threads ?? [];
}
export async function fetchRoutine(id: string): Promise<Routine> {
  return routineRequest(`/${encodeURIComponent(id)}`);
}

export async function runRoutineNow(id: string): Promise<{ id: string }> {
  return routineRequest(`/${encodeURIComponent(id)}/run`, { method: "POST" });
}

// One MCP server the user can see. Global servers (no namespace) are the
// developer's: always on and read-only. The user's own are on unless turned off.
export interface MCPServerInfo {
  name: string;
  namespace?: string;
  transport?: string;
  readOnly: boolean;
  oauth: boolean;
  // Present when OAuth connect is available: whether this user has connected.
  connected?: boolean;
  error?: string;
}

// A user-owned remote server. Headers are literal (API keys); the server rejects
// templates, private addresses, and names taken by global servers.
export interface MCPServerConfig {
  endpoint: string;
  transport?: "streamable-http" | "sse";
  toolPrefix?: string;
  headers?: Record<string, string>;
  // Only redirectUrl is required: without a client ID the server discovers the
  // authorization server and registers a client there. authUrl and tokenUrl pin
  // the endpoints for servers that publish no metadata, and need a clientId.
  authorization?: {
    clientId?: string;
    clientSecret?: string;
    authUrl?: string;
    tokenUrl?: string;
    redirectUrl: string;
    scopes?: string[];
  };
}

const mcpPath = (name: string) => `${API}/mcp/${encodeURIComponent(name)}`;

export function isGlobalMCPServer(server: MCPServerInfo): boolean {
  return !server.namespace;
}

export async function fetchMCPServers(): Promise<MCPServerInfo[]> {
  const r = await fetch(`${API}/mcp`);
  if (r.status === 404) return []; // no MCP store configured
  if (!r.ok) throw new Error(`MCP servers → ${r.status}`);
  return (await r.json()) ?? [];
}

export async function saveMCPServer(name: string, config: MCPServerConfig): Promise<void> {
  const r = await fetch(mcpPath(name), { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(config) });
  if (!r.ok) throw new Error(await r.text());
}

export async function deleteMCPServer(name: string): Promise<void> {
  const r = await fetch(mcpPath(name), { method: "DELETE" });
  if (!r.ok) throw new Error(await r.text());
}

// Open in a new tab to sign in; the provider must redirect to mcpCallbackUrl.
export function mcpConnectUrl(name: string): string {
  return `${mcpPath(name)}/connect`;
}

export function mcpCallbackUrl(name: string): string {
  return new URL(`${mcpPath(name)}/callback`, window.location.href).toString();
}
