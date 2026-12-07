import { useEffect, useRef, useState } from "react";
import { fetchMCPServers, mcpConnectUrl, type MCPServerInfo } from "./api";

function status(server: MCPServerInfo): string {
  const parts: string[] = server.alwaysOn ? ["Always on"] : [];
  if (server.transport) parts.push(server.transport);
  if (server.oauth) parts.push(server.connected === undefined ? "OAuth" : server.connected ? "OAuth · connected" : "OAuth · not connected");
  return parts.join(" · ");
}

// MCPLibrary lists the app's MCP servers and connects the user's account to
// those that sign in with OAuth. The app decides which servers there are.
export function MCPLibrary({onClose, onChanged}: {onClose: () => void; onChanged: () => void}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [servers, setServers] = useState<MCPServerInfo[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function load() {
    setBusy(true); setError("");
    try { setServers(await fetchMCPServers()); }
    catch (err) { setError(String(err)); }
    finally { setBusy(false); }
  }
  useEffect(() => {
    dialog.current?.showModal();
    void load();
    // OAuth sign-in happens in another tab; refresh connection status on return.
    const refresh = () => { void load(); onChanged(); };
    window.addEventListener("focus", refresh);
    return () => window.removeEventListener("focus", refresh);
  }, []);

  return <dialog ref={dialog} className="skill-library mcp-library" onCancel={onClose} aria-labelledby="mcp-library-title">
    <header><div><h2 id="mcp-library-title">MCP servers</h2><p>Remote tools the app gives its agents. Connect your account to servers that ask you to sign in.</p></div><button onClick={onClose} aria-label="Close MCP servers">Close</button></header>
    {error && <p role="alert" className="skill-library-error">{error}</p>}
    <section aria-label="MCP servers">
      <h3>Servers <span className="skill-count">{servers.length}</span></h3>
      {!servers.length && <p className="skill-empty">{busy ? "Loading servers…" : "No MCP servers."}</p>}
      {servers.map(server => <article key={server.name}>
        <div className="skill-summary"><strong>{server.name}</strong>
          <small>{status(server)}</small>
          {server.error && <p className="skill-library-error">{server.error}</p>}
        </div>
        <div className="skill-row-actions">
          {server.connected !== undefined && <a className="mcp-connect" href={mcpConnectUrl(server.name)} target="_blank" rel="noopener">{server.connected ? "Reconnect" : "Connect"}</a>}
        </div>
      </article>)}
    </section>
  </dialog>;
}
