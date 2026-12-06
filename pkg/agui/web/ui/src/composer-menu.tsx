import { createContext, useContext } from "react";
import * as Menu from "@radix-ui/react-dropdown-menu";
import { isGlobalMCPServer, type AgentServer, type MCPServerInfo, type SkillInfo } from "./api";

export const ComposerSkillsContext = createContext<{
  // The agent's skills that can't be turned off: built in, or picked by its config.
  alwaysOn: SkillInfo[];
  // The agent's other skills: on unless turned off.
  optional: SkillInfo[];
  choices: Record<string, boolean>;
  error: string;
  toggle: (name: string, enabled: boolean) => void;
}>({ alwaysOn: [], optional: [], choices: {}, error: "", toggle: () => {} });

export const ComposerMCPContext = createContext<{
  servers: MCPServerInfo[];
  // The agent's own servers, each with whether it is always on; null when the
  // server cannot say, and every listed server applies, built-in ones always on.
  agentServers: AgentServer[] | null;
  choices: Record<string, boolean>;
  error: string;
  toggle: (name: string, enabled: boolean) => void;
  canManage: boolean;
  onManage: () => void;
}>({ servers: [], agentServers: null, choices: {}, error: "", toggle: () => {}, canManage: false, onManage: () => {} });

// Only the agent's own servers are listed. Those always on can't be turned off:
// built-in ones, or ones the agent's config picks. The user's others are on
// unless turned off.
function MCPSubmenu() {
  const { servers: all, agentServers, choices, error, toggle, canManage, onManage } = useContext(ComposerMCPContext);
  const own = agentServers ? new Map(agentServers.map(server => [server.name, server.always_on])) : null;
  const servers = own ? all.filter(server => own.has(server.name)) : all;
  if (!canManage && !servers.length) return null;
  return <Menu.Sub>
    <Menu.SubTrigger className="composer-menu-item">MCP servers <span aria-hidden="true">›</span></Menu.SubTrigger>
    <Menu.Portal>
      <Menu.SubContent onClick={event => event.stopPropagation()} className="composer-menu composer-skills" sideOffset={6} collisionPadding={12}>
        <Menu.Label className="composer-skills-heading">MCP servers</Menu.Label>
        <p className="composer-skills-hint">Applies to the next run.</p>
        {error && <p className="composer-skills-hint" role="alert">{error}</p>}
        {!error && !servers.length && <p className="composer-skills-hint">{own ? "This agent uses no MCP servers." : "No MCP servers yet."}</p>}
        {servers.map(server => {
          const always = own ? own.get(server.name) === true : isGlobalMCPServer(server);
          const checked = always || (choices[server.name] ?? true);
          const problem = server.error ? "Needs fixing in Manage MCP servers" : server.connected === false ? "Not connected · connect in Manage MCP servers" : "";
          const note = always
            ? [isGlobalMCPServer(server) ? "Built in · always on" : "Yours · always on for this agent", problem].filter(Boolean).join(" · ")
            : problem;
          return <Menu.CheckboxItem key={server.name} className="composer-skill" role="switch"
            aria-label={server.name} checked={checked} disabled={always}
            onSelect={event => event.preventDefault()}
            onCheckedChange={enabled => toggle(server.name, enabled === true)}>
            <span className="composer-skill-copy"><strong>{server.name}</strong>
              {note && <small>{note}</small>}
            </span>
            <span className="skill-switch" data-checked={checked} aria-hidden="true"><span /></span>
          </Menu.CheckboxItem>;
        })}
        <Menu.Separator className="composer-menu-separator" />
        <Menu.Item asChild disabled={!canManage} onSelect={() => requestAnimationFrame(onManage)}>
          <button type="button" className="composer-menu-item composer-manage-skills" disabled={!canManage}>Manage MCP servers</button>
        </Menu.Item>
      </Menu.SubContent>
    </Menu.Portal>
  </Menu.Sub>;
}

// The agent's skills: those always on are listed first and can't be turned off;
// the optional ones are switches.
function SkillsSubmenu() {
  const { alwaysOn, optional, choices, error, toggle } = useContext(ComposerSkillsContext);
  return <Menu.Sub>
    <Menu.SubTrigger className="composer-menu-item">Skills <span aria-hidden="true">›</span></Menu.SubTrigger>
    <Menu.Portal>
      <Menu.SubContent onClick={event => event.stopPropagation()} className="composer-menu composer-skills" sideOffset={6} collisionPadding={12}>
        <Menu.Label className="composer-skills-heading">Skills</Menu.Label>
        <p className="composer-skills-hint">Applies to the next run.</p>
        {error && <p className="composer-skills-hint" role="alert">{error}</p>}
        {!error && !alwaysOn.length && !optional.length && <p className="composer-skills-hint">This agent has no skills.</p>}
        {alwaysOn.map(skill => <Menu.CheckboxItem key={`always:${skill.name}`} className="composer-skill" role="switch"
          aria-label={skill.name} title={skill.description || undefined} checked disabled onSelect={event => event.preventDefault()}>
          <span className="composer-skill-copy"><strong>{skill.name}</strong><small>Always on</small></span>
          <span className="skill-switch" data-checked aria-hidden="true"><span /></span>
        </Menu.CheckboxItem>)}
        {optional.map(skill => {
          const checked = choices[skill.name] ?? true;
          return <Menu.CheckboxItem key={skill.name} className="composer-skill" role="switch"
            aria-label={skill.name} title={skill.description || undefined} checked={checked}
            onSelect={event => event.preventDefault()}
            onCheckedChange={enabled => toggle(skill.name, enabled === true)}>
            <span className="composer-skill-copy"><strong>{skill.name}</strong></span>
            <span className="skill-switch" data-checked={checked} aria-hidden="true"><span /></span>
          </Menu.CheckboxItem>;
        })}
      </Menu.SubContent>
    </Menu.Portal>
  </Menu.Sub>;
}

// A stable slot component keeps the draft and uploaded files mounted when a
// skill choice changes. Radix supplies focus, keyboard and collision handling.
export function ComposerMenu({ onAddFile, disabled }: { onAddFile?: () => void; disabled?: boolean }) {
  return <Menu.Root>
    <Menu.Trigger asChild>
      <button type="button" className="composer-menu-trigger" disabled={disabled}
        aria-label="Attachments, skills and MCP servers" title="Attachments, skills and MCP servers">
        <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" aria-hidden="true"><path d="M12 5v14M5 12h14" /></svg>
      </button>
    </Menu.Trigger>
    <Menu.Portal>
      <Menu.Content onClick={event => event.stopPropagation()} className="composer-menu" side="top" align="start" sideOffset={8} collisionPadding={12}>
        {onAddFile && <>
          <Menu.Item className="composer-menu-item" onSelect={onAddFile}>Add attachment</Menu.Item>
          <Menu.Separator className="composer-menu-separator" />
        </>}
        <SkillsSubmenu />
        <MCPSubmenu />
      </Menu.Content>
    </Menu.Portal>
  </Menu.Root>;
}
