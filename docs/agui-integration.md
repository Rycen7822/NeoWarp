# External AG-UI Bot Integration Guide

This guide documents how to connect an external HTTP **AG-UI** (Agent-User Interaction) server to NeoWarp Bots using NeoWarp's pure-Go HTTP POST + SSE adapter (`core/chat/adapters/agui`).

## 1. Quick Setup in NeoWarp

### Via Desktop UI (Per-Bot — Recommended)

1. Open **Bots → Create New Bot** (or **Bot Settings → Agent & Model** for an existing Bot).
2. Choose **AG-UI** as the agent.
3. Fill in:
   - **AG-UI endpoint URL** *(required)*: `http://...` or `https://...` (for example `http://127.0.0.1:8000/agui`). Embedded URL credentials (`https://user:pass@...`) are rejected.
   - **Auth header** *(optional)*: Custom header name such as `X-API-Key`. Defaults to `Authorization`.
   - **Auth token** *(optional)*: Masked password field. Stored exclusively in the OS keystore (`relay.CredentialStore`) and never written to `bot.json` or SQLite.
4. Click **Test & load models** to probe `GET <endpoint>/models`.
   - If the server exposes `/models`, NeoWarp populates the model and reasoning-effort selector.
   - If the server returns `404` or `405` (since `/models` is optional in AG-UI), NeoWarp notes that `/models` is unsupported and you can leave **Model** blank or enter a manual model override.

### Via Daemon RPC (`protocol/rpcv1`)

- `bot.create` (`rpcv1.BotCreateParams`) and `bot.update` (`rpcv1.BotUpdateParams`):
  - `agent`: `"agui"`
  - `cli_home_overrides.agui`: endpoint URL (`http://` or `https://`)
  - `cli_home_overrides.agui_auth_header`: optional header name (default `"Authorization"`)
  - `agui_auth_token` *(write-only)*: sealed into the OS keystore; never echoed back
  - `clear_agui_auth_token` *(update only)*: deletes the sealed token slot
- `bot.get` / `bot.list` / `bot.create` / `bot.update` return `rpcv1.BotRecord.agui_has_auth_token` (`bool`) without ever returning the secret.
- `chat.models.list` accepts `agent_kind: "agui"` with `bot_id`, `session_id`, or draft `account_key` / `auth_header` / `auth_token`.

### Via Environment Variables (Global Fallback)

When no per-bot endpoint is configured (or for standalone `chat.session.create` with `provider_kind: "agui"`), NeoWarp falls back to:

- `NEOWARP_AGUI_URL` — endpoint URL
- `AGUI_AUTH_HEADER` — optional header name (default `Authorization`)
- `AGUI_AUTH_TOKEN` — optional auth token

## 2. Security & Credential Invariants

- **OS Keystore Sealing**: Per-bot tokens are sealed in `relay.CredentialStore` under slot `agui-endpoint` bound to `(bot.Folder, "agui-endpoint", endpointURL)`. Plaintext tokens in `cli_home_overrides` (`agui_auth_token` / `agui_token`) or embedded URL userinfo are rejected.
- **No Cross-Host Token Forwarding**:
  - Changing a Bot's AG-UI endpoint URL without providing a new token clears the previously sealed token.
  - Probing a draft `account_key` URL that differs from the Bot's saved URL never forwards the Bot's saved token.
  - Deleting a Bot wipes its sealed credential file (`ForgetBot`).
- **No 3xx Redirects**: Both `GET <endpoint>/models` and `POST <endpoint>` refuse HTTP `3xx` redirects (`ErrRedirectRefused`) to prevent auth header leakage.
- **Error Scrubbing**: All transport and upstream HTTP errors scrub `authToken` before returning or persisting.

## 3. HTTP Wire Contract

### Authentication Header Rules

- If `authToken` is non-empty and `authHeader` is empty or `Authorization` (case-insensitive), NeoWarp sends `Authorization: Bearer <token>` (avoiding double `Bearer ` if already prefixed).
- For any other header name (e.g. `X-API-Key`), NeoWarp sends `<authHeader>: <token>` verbatim.

### Optional Model Discovery: `GET <endpoint>/models`

- Timeout: `15s` (`DefaultProbeTimeout`), body cap `1 MiB`, cached per endpoint with 15-minute clock expiry.
- Request headers: `Accept: application/json` + optional auth header.
- Status handling:
  - `2xx`: JSON object supporting `models` and/or `data` arrays:
    ```json
    {
      "defaultModel": "my-agent-v1",
      "models": [
        {
          "id": "my-agent-v1",
          "displayName": "My Agent v1",
          "efforts": ["low", "medium", "high"],
          "defaultEffort": "medium",
          "contextWindow": 128000
        }
      ]
    }
    ```
  - `404` / `405`: Treated as `unsupported` (Bot still works with default or manual model override).
  - `401` / `403`: Reported as `signedOut` (authentication failure).

### Run Execution: `POST <endpoint>` (SSE)

- Request headers: `Content-Type: application/json`, `Accept: text/event-stream`, + optional auth header.
- Request body (`RunAgentInput`):
  ```json
  {
    "threadId": "agui-...",
    "runId": "run-...",
    "messages": [
      { "id": "sys-...", "role": "system", "content": "<bot SOUL/MEMORY/rules preamble>" },
      { "id": "usr-...", "role": "user", "content": "Hello" }
    ],
    "tools": [],
    "context": [],
    "state": {},
    "forwardedProps": {
      "model": "my-agent-v1",
      "openbotModel": "my-agent-v1",
      "effort": "medium"
    }
  }
  ```
  - Note: For multimodal prompts with image attachments, `user` message `content` is an array of `{"type":"text","text":"..."}` and `{"type":"binary","mimeType":"image/...","data":"<base64>"}` parts.
  - When a run is in read-only tool-free mode, `tools` is empty and `forwardedProps.openbotToolsOff = true`.

### Supported SSE Events (`data: <json>\n\n`)

Each SSE event payload is capped at `4 MiB` (`MaxSSEEventBytes`). Every successful stream **must** end with `RUN_FINISHED` (otherwise NeoWarp reports `ErrStreamTruncated`).

| Event `type` | Key Fields | NeoWarp Behavior |
|---|---|---|
| `RUN_STARTED` | `threadId`, `runId` | Marks turn active (once per turn) |
| `TEXT_MESSAGE_START` | `messageId`, `role` | Captures assistant message ID |
| `TEXT_MESSAGE_CONTENT` | `messageId`, `delta` | Streams assistant Markdown / OpenUI / SVG / LaTeX text |
| `TEXT_MESSAGE_END` | `messageId` | Closes text message |
| `REASONING_MESSAGE_CONTENT` / `THINKING_TEXT_MESSAGE_CONTENT` | `messageId`, `delta` | Streams collapsible thinking block |
| `TOOL_CALL_START` | `toolCallId`, `toolCallName` | Starts tool step card |
| `TOOL_CALL_ARGS` | `toolCallId`, `delta` | Buffers JSON arguments (never leaked to assistant text) |
| `TOOL_CALL_END` | `toolCallId` | Flushes structured tool input (extracting `file_path`/`path`) |
| `TOOL_CALL_RESULT` | `toolCallId`, `content`, `messageId` | Completes server-executed tool step and records output |
| `RUN_ERROR` | `message` | Emits scrubbed error and fails the turn |
| `RUN_FINISHED` | `usage`, `pendingToolCallIds` / `result.pendingToolCallIds` | Emits token usage (`inputTokens`, `outputTokens`, `cacheReadTokens`, `cacheWriteTokens`, `contextWindow`) and finishes turn (or continues up to `MaxToolRounds = 64` for host-executed `pendingToolCallIds`) |

## 4. Generative UI Support

Because AG-UI Bots run inside NeoWarp's Bot surface (`EnableOpenUI == true`), your AG-UI server can stream standard Markdown, LaTeX (`$...$` / `$$...$$`), sanitized ```` ```svg ````, or fenced ```` ```openui ```` blocks inside `TEXT_MESSAGE_CONTENT` and NeoWarp renders them natively with zero WebView.

## 5. Minimal Local Test Server (Python stdlib)

Save as a scratch script (for example under `.work/tmp/agui_demo.py`) and run `python agui_demo.py`, then create an AG-UI Bot pointing to `http://127.0.0.1:8787/agui`:

```python
import json
from http.server import BaseHTTPRequestHandler, HTTPServer

TOKEN = "dev-token"


class Handler(BaseHTTPRequestHandler):
    def _auth_ok(self):
        return self.headers.get("Authorization") == f"Bearer {TOKEN}"

    def do_GET(self):
        if self.path != "/agui/models":
            self.send_error(404)
            return
        if not self._auth_ok():
            self.send_error(401)
            return
        body = json.dumps({
            "defaultModel": "demo-v1",
            "models": [{"id": "demo-v1", "displayName": "Demo AG-UI v1", "contextWindow": 128000}],
        }).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        if self.path != "/agui":
            self.send_error(404)
            return
        if not self._auth_ok():
            self.send_error(401)
            return
        n = int(self.headers.get("Content-Length", "0"))
        req = json.loads(self.rfile.read(n) or b"{}")
        user_msg = next((m.get("content", "") for m in reversed(req.get("messages", [])) if m.get("role") == "user"), "")
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.end_headers()
        for ev in [
            {"type": "RUN_STARTED", "threadId": req.get("threadId", ""), "runId": req.get("runId", "")},
            {"type": "TEXT_MESSAGE_START", "messageId": "m1", "role": "assistant"},
            {"type": "TEXT_MESSAGE_CONTENT", "messageId": "m1", "delta": f"AG-UI echo: {user_msg}"},
            {"type": "TEXT_MESSAGE_END", "messageId": "m1"},
            {"type": "RUN_FINISHED", "threadId": req.get("threadId", ""), "runId": req.get("runId", ""),
             "usage": {"inputTokens": 12, "outputTokens": 8, "contextWindow": 128000}},
        ]:
            self.wfile.write(f"data: {json.dumps(ev)}\n\n".encode())
            self.wfile.flush()


HTTPServer(("127.0.0.1", 8787), Handler).serve_forever()
```
