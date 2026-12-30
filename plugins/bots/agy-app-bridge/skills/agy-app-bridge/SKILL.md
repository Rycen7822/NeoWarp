---
name: agy-app-bridge
description: "Use when a NeoWarp Bot needs to inspect Antigravity App bridge health, discover active Antigravity App conversations, read trailing transcript summaries, or send a message to an Antigravity App session via the `agy_bridge` MCP tool."
---

# Antigravity App Bridge (`agy_bridge`)

Use the single thin MCP tool `agy_bridge` (provided by the external `agy-app-bridge` Bot plugin) to communicate with Antigravity App sessions through the managed Global Plugin Sidecar and official `agentapi send-message`.

## Actions (`action` + optional `params`)

### 1. `status` — Inspect bridge installation & Sidecar liveness
- `params`:
  - `target` (string, optional): filter by target ID (`"local"` or `"wsl:<distro>"`).
- Returns: `enabled`, `target_mode`, `default_delivery_mode`, `targets[]` (`id`, `label`, `state`, `sidecar_online`, `agentapi_available`, `last_heartbeat_ago_ms`, `runtime`, `detail`, `error`).
- States: `online` | `waiting` | `drifted` | `not_installed` | `error`.

### 2. `sessions` — List Antigravity App conversations (read-only)
- `params`:
  - `target` (string, optional): target ID; defaults to an online target.
  - `active_only` (bool): exclude killed conversations.
  - `running_only` (bool): only conversations currently running (`not_fully_idle` or `RUNNING`).
  - `workspace_contains` (string): case-insensitive substring match against `workspace_uris`.
  - `limit` (int, default `20`, max `100`).
- Returns: `target_id`, `server_now`, `sessions[]` (`conversation_id`, `title`, `status`, `not_fully_idle`, `step_count`, `last_modified_time`, `idle_seconds`, `workspace_uris`).

### 3. `read_tail` — Read trailing entries with full formal outputs hydrated from `transcript_full.jsonl`
- `params`:
  - `conversation_id` (string, required)
  - `target` (string, optional)
  - `limit` (int, default `10`, max `50`)
  - `max_item_chars` (int, optional, max `32768`; when omitted, formal outputs `PLANNER_RESPONSE`/`NOTIFY_USER`/`USER_INPUT` return in full up to `32768` chars and only fold beyond 32K, while intermediate tool items default to `4000`)
- Returns: `target_id`, `conversation_id`, `items[]` (`step_index`, `source`, `type`, `status`, `created_at`, `model`, `content`, `truncated`, `total_chars`, `tool_calls`).

### 4. `send` — Deliver a message via official `agentapi send-message`
- `params`:
  - `conversation_id` (string, required)
  - `message` (string, required, max 16 KB)
  - `target` (string, optional)
  - `mode` (string, optional): `"as_user"` (default, runs `agentapi send-message --as-user` to continue the conversation as user) or `"notify"` (agent notification with optional `title`).
  - `title` (string, optional, used when `mode == "notify"`).
  - `model` (string, optional, used when `mode == "as_user"`, e.g. `"flash"`, `"pro"`).
  - `wait_receipt_ms` (int, default `3000`, max `15000`).
- Returns: `message_id`, `target_id`, `conversation_id`, `mode`, `status` (`"sent"` | `"queued"` | `"failed"` | `"expired"`), `stderr` (if failed), `sent_at`.

## Recommended Workflow & Guardrails

1. Call `action: "status"` first if unsure whether Antigravity App's Sidecar is online.
2. If a target reports `waiting` or offline heartbeat (>45s), do **not** retry blindly — tell the user to confirm `neowarp-agy-bridge` is enabled in Antigravity App Plugins or restart Antigravity App once.
3. Discover the target conversation with `action: "sessions"`, inspect recent progress with `action: "read_tail"` only if needed, then deliver one concise message with `action: "send"`.
4. Outgoing messages are automatically prefixed with `[NeoWarp Bot "<name>" (bot_id=<id>, session_id=<sid>)]` and rate-limited to `4` messages per `60s` per conversation.
5. If `mode: "as_user"` returns a permission/cross-project error in `stderr`, report the exact error and only fall back to `mode: "notify"` when appropriate.
