import { createAGUITransport, useChat, type Message } from "@hastekit/react";
import { useState, type FormEvent } from "react";
import { createRoot } from "react-dom/client";

const transport = createAGUITransport({ baseUrl: "/api/agui" });

// Currency is the Python agent itself; Assistant runs in Go and has it as a
// sub-agent. The UI cannot tell them apart.
const agents = {
  Currency: "Remote agent, over A2A",
  Assistant: "Local agent, with Currency as a sub-agent",
};

function App() {
  const [agent, setAgent] = useState<keyof typeof agents>("Currency");
  return (
    <>
      <nav>
        {Object.entries(agents).map(([name, about]) => (
          <button
            key={name}
            aria-pressed={name === agent}
            onClick={() => setAgent(name as keyof typeof agents)}
          >
            <strong>{name}</strong>
            <small>{about}</small>
          </button>
        ))}
      </nav>
      <Chat key={agent} agent={agent} />
    </>
  );
}

function Chat({ agent }: { agent: string }) {
  const chat = useChat({ agent, transport });
  const [draft, setDraft] = useState("");

  function submit(event: FormEvent) {
    event.preventDefault();
    const text = draft.trim();
    if (!text) return;
    setDraft("");
    // Joins the run in progress, or starts one. Errors are kept in chat.error.
    chat.steer(text).catch(() => {});
  }

  return (
    <div className="chat">
      <aside>
        <button onClick={() => chat.newThread()}>New chat</button>
        {chat.threads.map((thread) => (
          <button
            key={thread.thread_id}
            aria-pressed={thread.thread_id === chat.threadId}
            onClick={() => chat.selectThread(thread.thread_id).catch(() => {})}
          >
            {thread.title || "Untitled"}
          </button>
        ))}
      </aside>
      <main>
        <div className="messages">
          {chat.messages.map((message) => (
            <Row key={message.id} message={message} />
          ))}
          {chat.error && <p role="alert">{chat.error.message}</p>}
        </div>
        <form onSubmit={submit}>
          <input
            aria-label="Message"
            placeholder="convert 100 USD to EUR"
            value={draft}
            onChange={(event) => setDraft(event.target.value)}
          />
          <button>Send</button>
          {chat.isRunning && (
            <button type="button" onClick={() => chat.stop().catch(() => {})}>
              Stop
            </button>
          )}
        </form>
      </main>
    </div>
  );
}

function Row({ message }: { message: Message }) {
  const text = typeof message.content === "string" ? message.content : "";
  return (
    <>
      {text && (
        <p className={message.role}>
          {message.role === "tool" && <small>Sub-agent's reply</small>}
          {text}
        </p>
      )}
      {message.toolCalls?.map((call) => (
        <p key={call.id} className="tool">
          <small>{call.function.name}</small>
          {call.function.arguments}
        </p>
      ))}
    </>
  );
}

createRoot(document.getElementById("root")!).render(<App />);
