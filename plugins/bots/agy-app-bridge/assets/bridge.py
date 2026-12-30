#!/usr/bin/env python3
import argparse
import datetime
import json
import os
import re
import shutil
import signal
import sqlite3
import subprocess
import sys
import time
import urllib.parse

MAX_STDERR_CHARS = 4096
POLL_INTERVAL_SEC = 0.35
DEFAULT_HEARTBEAT_SEC = 15.0
DEFAULT_SEND_TIMEOUT_SEC = 15.0
STOP_REQUESTED = False


def _handle_stop(_signum, _frame):
    global STOP_REQUESTED
    STOP_REQUESTED = True


def utc_now_iso():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def parse_iso_utc(raw):
    if not raw or not isinstance(raw, str):
        return None
    s = raw.strip()
    if s.endswith("Z"):
        s = s[:-1] + "+00:00"
    try:
        dt = datetime.datetime.fromisoformat(s)
    except ValueError:
        return None
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=datetime.timezone.utc)
    return dt.astimezone(datetime.timezone.utc)


def atomic_write_json(path, payload):
    parent = os.path.dirname(path)
    if parent:
        os.makedirs(parent, exist_ok=True)
    tmp = f"{path}.{os.getpid()}.tmp"
    data = json.dumps(payload, ensure_ascii=False, indent=2) + "\n"
    with open(tmp, "w", encoding="utf-8", newline="\n") as fh:
        fh.write(data)
        fh.flush()
    os.replace(tmp, path)


def resolve_agentapi_cmd():
    cand = shutil.which("agentapi")
    if cand:
        lower = cand.lower()
        if lower.endswith(".bat") or lower.endswith(".cmd"):
            extracted = _extract_bat_agy(cand)
            if extracted:
                return [extracted, "agentapi"], cand
        return [cand], cand
    agy = shutil.which("agy")
    if agy:
        return [agy, "agentapi"], agy
    return None, ""


def _extract_bat_agy(bat_path):
    try:
        with open(bat_path, "r", encoding="utf-8", errors="ignore") as fh:
            text = fh.read()
    except OSError:
        return ""
    m = re.search(r'"([^"]+agy\.exe)"\s+agentapi', text, re.IGNORECASE)
    if m and os.path.isfile(m.group(1)):
        return m.group(1)
    return ""


def write_heartbeat(hb_path, cfg, cmd_path):
    payload = {
        "target_id": cfg.get("target_id", ""),
        "target_key": cfg.get("target_key", ""),
        "pid": os.getpid(),
        "runtime": "python",
        "agentapi_available": bool(cmd_path),
        "agentapi_path": cmd_path or "",
        "updated_at": utc_now_iso(),
    }
    try:
        atomic_write_json(hb_path, payload)
    except OSError:
        pass


def handle_sessions_request(req_path, resp_path, agy_data_dir):
    limit = 100
    try:
        with open(req_path, "r", encoding="utf-8") as fh:
            req = json.load(fh)
        if isinstance(req, dict) and isinstance(req.get("limit"), int) and req["limit"] > 0:
            limit = min(req["limit"], 200)
    except Exception:
        pass

    db_path = os.path.join(agy_data_dir, "conversation_summaries.db")
    result = {"server_now": utc_now_iso(), "sessions": [], "error": ""}
    if not os.path.isfile(db_path):
        result["error"] = f"conversation_summaries.db not found: {db_path}"
    else:
        try:
            quoted = urllib.parse.quote(db_path, safe="/:\\")
            uri = f"file:{quoted}?mode=ro"
            conn = sqlite3.connect(uri, uri=True, timeout=2.0)
            try:
                cur = conn.execute(
                    "SELECT conversation_id, title, status, not_fully_idle, killed, "
                    "step_count, last_modified_time, workspace_uris, source, preview "
                    "FROM conversation_summaries "
                    "ORDER BY last_modified_time DESC LIMIT ?",
                    (limit,),
                )
                rows = []
                for r in cur.fetchall():
                    uris = []
                    if isinstance(r[7], str) and r[7].strip():
                        try:
                            parsed = json.loads(r[7])
                            if isinstance(parsed, list):
                                uris = [str(u) for u in parsed if isinstance(u, str)]
                        except ValueError:
                            pass
                    rows.append({
                        "conversation_id": r[0] or "",
                        "title": r[1] or "",
                        "status": r[2] or "",
                        "not_fully_idle": bool(r[3]),
                        "killed": bool(r[4]),
                        "step_count": int(r[5] or 0),
                        "last_modified_time": str(r[6] or ""),
                        "workspace_uris": uris,
                        "source": r[8] or "",
                        "preview": (r[9] or "")[:300],
                    })
                result["sessions"] = rows
            finally:
                conn.close()
        except Exception as exc:
            result["error"] = str(exc)

    try:
        atomic_write_json(resp_path, result)
    except OSError:
        pass
    try:
        os.remove(req_path)
    except OSError:
        pass


def process_message(msg_path, receipts_dir, base_cmd):
    msg_id = os.path.splitext(os.path.basename(msg_path))[0]
    try:
        try:
            with open(msg_path, "r", encoding="utf-8") as fh:
                msg = json.load(fh)
        except Exception as exc:
            _write_receipt(receipts_dir, msg_id, "", "failed", f"invalid message json: {exc}")
            return

        msg_id = str(msg.get("message_id") or msg_id)
        conv_id = str(msg.get("conversation_id") or "").strip()
        mode = str(msg.get("mode") or "as_user").strip().lower()
        if mode not in ("as_user", "notify"):
            mode = "as_user"
        content = str(msg.get("message") or "")
        title = str(msg.get("title") or "").strip()
        model = str(msg.get("model") or "").strip()

        exp = parse_iso_utc(msg.get("expires_at"))
        if exp is not None and datetime.datetime.now(datetime.timezone.utc) > exp:
            _write_receipt(receipts_dir, msg_id, conv_id, "expired", "message expired before delivery")
            return

        if not conv_id or conv_id.startswith("-") or not content:
            _write_receipt(receipts_dir, msg_id, conv_id, "failed", "missing or invalid conversation_id/message")
            return

        if not base_cmd:
            _write_receipt(receipts_dir, msg_id, conv_id, "failed", "agentapi command not found in PATH")
            return

        argv = list(base_cmd) + ["send-message"]
        if mode == "as_user":
            argv.append("--as-user")
            if model and not model.startswith("-"):
                argv.append(f"--model={model}")
        elif title:
            argv.append(f"--title={title}")
        argv.extend([conv_id, content])

        timeout_sec = float(msg.get("timeout_sec") or DEFAULT_SEND_TIMEOUT_SEC)
        timeout_sec = max(2.0, min(timeout_sec, 60.0))

        try:
            proc = subprocess.run(
                argv,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                encoding="utf-8",
                errors="replace",
                timeout=timeout_sec,
                check=False,
            )
            if proc.returncode == 0:
                _write_receipt(receipts_dir, msg_id, conv_id, "sent", "")
            else:
                err = (proc.stderr or proc.stdout or f"exit code {proc.returncode}").strip()
                _write_receipt(receipts_dir, msg_id, conv_id, "failed", err[:MAX_STDERR_CHARS])
        except subprocess.TimeoutExpired:
            _write_receipt(receipts_dir, msg_id, conv_id, "failed", f"agentapi send-message timed out after {int(timeout_sec)}s")
        except Exception as exc:
            _write_receipt(receipts_dir, msg_id, conv_id, "failed", str(exc)[:MAX_STDERR_CHARS])
    finally:
        _safe_remove(msg_path)


def _write_receipt(receipts_dir, msg_id, conv_id, status, stderr_text):
    payload = {
        "message_id": msg_id,
        "conversation_id": conv_id,
        "status": status,
        "stderr": stderr_text,
        "sent_at": utc_now_iso(),
    }
    try:
        atomic_write_json(os.path.join(receipts_dir, f"{msg_id}.json"), payload)
    except OSError:
        pass


def _safe_remove(path):
    try:
        os.remove(path)
    except OSError:
        pass


def run_sidecar(config_path):
    with open(config_path, "r", encoding="utf-8") as fh:
        cfg = json.load(fh)

    target_key = str(cfg.get("target_key") or "local").strip()
    queue_root = str(cfg.get("queue_root") or "").strip()
    agy_data_dir = str(cfg.get("antigravity_data_dir") or "").strip()
    hb_interval = float(cfg.get("heartbeat_interval_sec") or DEFAULT_HEARTBEAT_SEC)
    hb_interval = max(2.0, min(hb_interval, 60.0))

    plugin_root = os.path.abspath(os.path.join(os.path.dirname(os.path.abspath(config_path)), "..", ".."))
    managed_marker = os.path.join(plugin_root, ".neowarp-managed.json")

    outbox_dir = os.path.join(queue_root, "outbox", target_key)
    receipts_dir = os.path.join(queue_root, "receipts", target_key)
    hb_path = os.path.join(queue_root, "heartbeat", f"{target_key}.json")
    uninstall_signal = os.path.join(queue_root, "control", f"{target_key}.uninstall")
    req_path = os.path.join(queue_root, "requests", target_key, "sessions.req")
    resp_path = os.path.join(queue_root, "responses", target_key, "sessions.json")

    os.makedirs(outbox_dir, exist_ok=True)
    os.makedirs(receipts_dir, exist_ok=True)

    def should_stop():
        return STOP_REQUESTED or os.path.exists(uninstall_signal) or not os.path.exists(managed_marker)

    last_hb = 0.0
    try:
        while not should_stop():
            base_cmd, cmd_path = resolve_agentapi_cmd()
            now = time.monotonic()
            if now - last_hb >= hb_interval or last_hb == 0.0:
                write_heartbeat(hb_path, cfg, cmd_path)
                last_hb = now

            if agy_data_dir and os.path.exists(req_path):
                handle_sessions_request(req_path, resp_path, agy_data_dir)

            try:
                with os.scandir(outbox_dir) as it:
                    entries = sorted(
                        (e.path for e in it if e.is_file() and e.name.endswith(".json") and not e.name.endswith(".tmp")),
                    )
            except OSError:
                entries = []

            for msg_path in entries:
                if should_stop():
                    return 0
                process_message(msg_path, receipts_dir, base_cmd)

            time.sleep(POLL_INTERVAL_SEC)
    finally:
        _safe_remove(hb_path)
    return 0


def main():
    signal.signal(signal.SIGTERM, _handle_stop)
    signal.signal(signal.SIGINT, _handle_stop)

    parser = argparse.ArgumentParser(description="NeoWarp Antigravity App Sidecar Bridge")
    parser.add_argument("--config", "-config", default="", help="Path to bridge_config.json")
    args = parser.parse_args()

    cfg_path = args.config
    if not cfg_path:
        cfg_path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "bridge_config.json")
    return run_sidecar(cfg_path)


if __name__ == "__main__":
    sys.exit(main())
