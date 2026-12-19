# AI Assistant

The ATC Assistant is a read-only homelab copilot built into the dashboard. It
answers questions about hosts, containers, virtual machines, services, storage
and recent tasks from ATC's own data, and it can call a small closed set of
read-only tools. It can never change host state.

- **Backend:** `backend-go/pkg/assistant` (provider proxy, tool registry, prompt
  assembly, streaming engine, HTTP API).
- **Frontend:** `src/components/AssistantChatPanel.tsx` (chat drawer) and
  `src/components/AssistantProviderSettings.tsx` (provider settings page).
- **Client helpers:** `src/utils/assistantClient.ts`.

---

## 1. Safety boundary

The assistant's capabilities are defined by a **closed tool registry**
(`assistant.NewReadOnlyRegistry`). A model can only invoke tools that are
registered there, and the registry contains only readers:

| Tool | Reads |
|---|---|
| `list_hosts` | The inventory host list (optionally filtered) |
| `get_host` | One host's full cached record |
| `list_containers` | Cached Podman/Docker containers, pods and service users |
| `get_host_telemetry` | Cached CPU/memory/load/sensor telemetry |
| `get_host_section` | One allowlisted cached section (VMs, storage, shares, disks, interfaces, firewall, users, packages, privilege, tailscale, systemd) |
| `list_tasks` | Recent task history |
| `read_host_plugin` | A registered plugin's `Reader.Read` output (e.g. `system/service`, `container/podman`) |

There is deliberately **no** shell tool, no Ansible tool, no file tool and no
free-form HTTP tool. This is enforced server-side, not by the prompt:

- The model is only ever sent the registry's specs.
- Tool calls are dispatched by name through `Registry.Execute`; an unregistered
  name returns `ErrUnknownTool` and nothing runs (`TestUnknownToolNeverExecutes`).
- `read_host_plugin` only invokes `plugin.Reader.Read`; a plugin without a
  `Reader` is rejected, and `Actor.Compile` (the mutation path) is never called.
- Tool results are redacted for credential-shaped keys before they reach the
  model or the UI.

If the operator asks for a change, the assistant explains that it is read-only
and points at the matching dashboard view or Ansible playbook.

---

## 2. Providers

Three provider families are supported:

| ID | API | Default endpoint | Default model |
|---|---|---|---|
| `openai` | OpenAI Chat Completions (also vLLM, llama.cpp server, LM Studio, gateways) | `https://api.openai.com/v1` | `gpt-4o-mini` |
| `anthropic` | Anthropic Messages | `https://api.anthropic.com` | `claude-sonnet-4-5` |
| `ollama` | Ollama native `/api/chat` | `http://127.0.0.1:11434` | `llama3.1` |

The active provider, model and endpoint are configured in the UI under
**Datacenter → Settings → AI Assistant → Model Provider**
(`#/datacenter/settings/assistant/provider`), or through
`GET/PUT /api/assistant/config`.

### API keys

Keys are **never** persisted by the assistant and never returned by the API.
Resolution order per provider:

1. `ATC_ASSISTANT_API_KEY` (works for every provider)
2. Provider-specific variable: `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, or
   `OLLAMA_API_KEY` (only needed when the local server is behind auth)
3. The Ansible Vault variable named in the settings page's
   **API Key Vault Variable** field (`apiKeyVaultSecretId`), decrypted by the
   same process-wide vault resolver SSH credentials use.

The settings API reports only a mask and the source, for example
`•••••••• (env: OPENAI_API_KEY)` or `•••••••• (vault: assistant_api_key)`.
Ollama needs no key for a plain local server.

`ATC_ASSISTANT_BASE_URL` overrides the stored endpoint at runtime (useful for a
local gateway). Other `.env` knobs are documented in `.env.example`.

---

## 3. HTTP API

All routes are served by the Go daemon (`backend-go/main.go`):

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/api/assistant/config` | Provider configuration with secrets masked |
| `PUT` | `/api/assistant/config` | Validate and persist provider configuration |
| `GET` | `/api/assistant/tools` | The read-only tool registry (`readOnly: true`) |
| `POST` | `/api/assistant/chat` | Stream a chat turn as Server-Sent Events |
| `POST` | `/api/assistant/test` | One real provider round-trip to check connectivity |

`POST /api/assistant/chat` takes the visible history:

```json
{ "messages": [{ "role": "user", "content": "Which hosts run containers?" }] }
```

and streams `data:` JSON events:

```text
{"type":"delta","text":"Checking the inventory…"}
{"type":"tool_call","toolCallId":"call_1","toolName":"list_hosts","arguments":{}}
{"type":"tool_result","toolCallId":"call_1","toolName":"list_hosts","ok":true,"result":[...]}
{"type":"delta","text":"Three hosts are in the inventory."}
{"type":"done"}
```

Failures are reported as `{"type":"error","error":"…"}` with the real provider
or transport message (never the key). Only `user` and `assistant` history is
accepted; a client cannot forge `system` or `tool` messages.

---

## 4. Using the assistant

1. Open the **Assistant** button in the top bar.
2. Ask a question, for example:
   - "Which hosts are in the inventory?"
   - "What containers run on the first host?"
   - "Show recent failed tasks."
3. Answers stream in; tool calls appear as small chips (green = read
   succeeded, red = the tool returned a real error).
4. Conversation history is kept in this browser (`localStorage`,
   `atc.assistant.history.v1`, last 60 messages). **Clear** forgets it.

If the provider is misconfigured the panel says so explicitly:
missing key, unreachable endpoint, HTTP status and provider error text.

---

## 5. Development and tests

Offline tests never call a real model. They use `httptest` fake model servers
and scripted providers:

```bash
# Go: providers, tool routing, prompt assembly, refusal boundary, API
cd backend-go && go test ./pkg/assistant/

# Frontend: SSE parsing, reducer, history, panel and settings rendering
node --import tsx --test src/utils/assistantClient.test.ts \
  src/components/AssistantChatPanel.test.tsx \
  src/components/AssistantProviderSettings.test.tsx
```

The full project gates remain `just check` (`lint`, `test`, `go-test`,
`build`).

To add a tool, register it in `NewReadOnlyRegistry` and back it with a
`DataSource` read method. Do not add anything that executes commands, stages
Ansible or performs writes: the assistant's contract is read-only by
construction.
