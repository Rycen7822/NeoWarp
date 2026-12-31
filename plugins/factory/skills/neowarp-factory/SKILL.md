---
name: neowarp-factory
description: "Use when a NeoWarp Bot needs to supervise Software Factory blueprints, inspect or start runs, pause/resume/retry stages, summarize progress, or approve low-risk L1/L2 tool confirmations via the `neowarp-factory` MCP server."
---

# NeoWarp Software Factory Supervisor (`neowarp-factory`)

Use the `neowarp-factory` stdio MCP server (injected only when the Factory plugin is installed and enabled) to supervise blueprint runs safely on behalf of the user.

## Available MCP Tools

1. **`factory_list`** — List registered factories (`factory_id`, `name`, `status`, `safety_preset_override`, `control_epoch`).
2. **`factory_run_start`** — Start a frozen blueprint run (`factory_id`, `root_dir` or `definition_id`, optional `work_dir`, `base_ref`, `origin_dedup_key`).
3. **`factory_run_status`** — Inspect a specific blueprint run (`run_id`) or list recent runs (`factory_id`, optional `status`, `limit`).
4. **`factory_run_pause`** — Pause an active blueprint run (`run_id`, optional `reason`).
5. **`factory_run_resume`** — Resume a paused blueprint run (`run_id`).
6. **`factory_stage_retry`** — Cancel/release a stalled stage run or enqueue a wakeup retry (`factory_id`, `issue_id` or `run_id`, optional `agent_id`, `reason`).
7. **`factory_run_summary`** — Retrieve a concise run status, stage progression, Token+Turn quota snapshot, and pending approval summary (`factory_id`, optional `run_id`).
8. **`factory_approve_low_risk`** — Approve or reject a pending **L1/L2** `tool_confirmation` approval (`approval_id`, `decision`: `"approve"` | `"reject"`, `risk_level`: `"L1"` | `"L2"`, optional `comment`). Requires `allow_worker_approvals=true`.

## Mandatory L3 Human-Only Redline

- **NEVER attempt to approve, override, or bypass L3 actions.** Both the NeoWarp Host (`core/factoryhost`) and the Factory plugin enforce a non-overridable `403 Forbidden` redline rejecting `caller_kind="bot"` on all L3 items:
  - `blueprint_human_gate` (`waiting_human`)
  - `budget_override_required` (Token+Turn quota hard-stop unlock)
  - PR merge, default/protected branch push, and `safe_output_publish` release gates
  - Skill evolution promotion (`AGENTS.md` / `.agents/` writes)
  - `factory.emergency_resume` after an Emergency STOP
- Whenever a run is blocked on an L3 gate or quota hard stop, report the exact `approval_id`, `factory_id`, `run_id`, and summary to the user so a human can approve it in the NeoWarp desktop inbox (or Feishu if `allow_feishu_l3_approval` is explicitly enabled).
- Do not poll in tight loops; summarize state changes concisely and surface actionable blockers.
