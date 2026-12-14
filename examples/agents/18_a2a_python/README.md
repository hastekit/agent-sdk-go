# A2A with the official Python SDK

Agents written with the official A2A Python SDK (`a2a-sdk` **1.4.1**) and a
Hastekit server, each using the other:

```text
React app ─ AG-UI ─▶ Hastekit ─┬─ Currency ──────────────── A2A ─▶ currency_agent.py
                               └─ Assistant ─ ask_currency ─ A2A ─▶ currency_agent.py
trip_agent.py ─ A2A ─▶ Hastekit's Assistant
```

- `currency_agent.py` is somebody else's agent. `main.go` uses it twice: as an
  agent users chat with (`NewRemoteAgentProxy`), and as a sub-agent of `Assistant`
  (`NewRemoteAgentTool`). Its rates are made up.
- `trip_agent.py` is an outside agent that calls `Assistant` over A2A.
- `ui/` is a small chat app on `@hastekit/react`.

## Test it

From this directory, with Go, and Python 3.10+:

```sh
python3 -m venv .venv
.venv/bin/pip install -r requirements.txt
.venv/bin/python test_interop.py
```

It starts everything itself and needs no model or key. It covers streaming,
questions answered in the next turn, conversations kept apart, failures,
stopping and steering, and the chain of all three agents.

## Run it

```sh
.venv/bin/python currency_agent.py   # :8090
go run . -scripted                   # :8087, in another terminal
```

`-scripted` is the default without `OPENAI_API_KEY`; with one, leave it out and
`Assistant` uses OpenAI. Then open the React app at http://localhost:5190:

```sh
(cd ../../../packages/react && npm ci && npm run build)
cd ui && npm install && npm run dev
```

or call the assistant from outside:

```sh
.venv/bin/python trip_agent.py 'convert 100 USD to EUR'
```

Try `convert 50 GBP` (it asks which currency), `slow` (then Stop, or another
message), `refuse` and `fail`.
