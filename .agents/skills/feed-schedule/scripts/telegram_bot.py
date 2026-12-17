#!/usr/bin/env python3
"""Minimal zero-dependency Telegram bot for feeding schedules via `agy -p`."""

import json
import os
import re
import subprocess
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime
from pathlib import Path


def load_dotenv(path: Path) -> dict[str, str]:
    env: dict[str, str] = {}
    if not path.is_file():
        return env
    for raw in path.read_text(encoding="utf-8").splitlines():
        line = raw.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        k = k.strip()
        v = v.strip().strip('"').strip("'")
        env[k] = v
    return env


BOT_DIR = Path(__file__).resolve().parent
CFG = {**load_dotenv(BOT_DIR / ".env"), **os.environ}

BOT_TOKEN = CFG["TELEGRAM_BOT_TOKEN"]
ALLOWED_USER_ID = int(CFG["ALLOWED_TELEGRAM_USER_ID"])
WORKSPACE_DIR = Path(CFG.get("WORKSPACE_DIR", str(Path.home() / "work/ums-schedule-api")))
AGY_BIN = CFG.get("AGY_BIN", str(Path.home() / ".local/bin/agy"))
AGY_MODEL = CFG.get("AGY_MODEL", "gemini-4-hydrogen-medium")
AGY_EFFORT = CFG.get("AGY_EFFORT", "medium")
AGY_TIMEOUT = int(CFG.get("AGY_TIMEOUT_SECONDS", "600"))
STATE_FILE = BOT_DIR / "state.json"

TG_API = f"https://api.telegram.org/bot{BOT_TOKEN}"
TG_FILE_API = f"https://api.telegram.org/file/bot{BOT_TOKEN}"

RUN_LOCK = threading.Lock()
STATE_LOCK = threading.Lock()
CURRENT_PROC: subprocess.Popen | None = None
DEBOUNCE_TIMER: threading.Timer | None = None
PENDING_FILES: list[str] = []
PENDING_CAPTION: str = ""


def load_state() -> dict:
    if STATE_FILE.is_file():
        try:
            data = json.loads(STATE_FILE.read_text(encoding="utf-8"))
            data.setdefault("kind", None)
            return data
        except Exception:
            pass
    return {"conversation_id": None, "folder": None, "kind": None}


def save_state(state: dict) -> None:
    STATE_FILE.write_text(json.dumps(state, indent=2), encoding="utf-8")


def tg_call(method: str, payload: dict | None = None, timeout: int = 40) -> dict:
    data = json.dumps(payload or {}).encode("utf-8") if payload is not None else None
    req = urllib.request.Request(
        f"{TG_API}/{method}",
        data=data,
        headers={"Content-Type": "application/json"} if data else {},
    )
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return json.loads(resp.read().decode("utf-8"))


def send_msg(chat_id: int, text: str, reply_markup: dict | None = None) -> None:
    text = text.strip() or "(empty response)"
    chunks = [text[i : i + 4000] for i in range(0, len(text), 4000)]
    for idx, chunk in enumerate(chunks):
        payload: dict = {"chat_id": chat_id, "text": chunk}
        if reply_markup and idx == len(chunks) - 1:
            payload["reply_markup"] = reply_markup
        try:
            tg_call("sendMessage", payload)
        except Exception as exc:
            print(f"[tg sendMessage error] {exc}", flush=True)


KIND_ALIASES = {
    "practical": "practicals",
    "practicals": "practicals",
    "discussion": "practicals",
    "final": "finals",
    "finals": "finals",
    "midterm": "midterms",
    "midterms": "midterms",
    "quiz": "quizzes",
    "quizzes": "quizzes",
    "inbox": "inbox",
}


def detect_kind(hint: str, fallback: str | None = None) -> str:
    low = hint.lower()
    if re.search(r"\bfinals?\b", low):
        return "finals"
    if re.search(r"\b(practicals?|discussions?)\b", low):
        return "practicals"
    if re.search(r"\bmidterms?\b", low):
        return "midterms"
    if re.search(r"\bquiz(zes)?\b", low):
        return "quizzes"
    return fallback or "inbox"


def slugify(name: str) -> str:
    s = re.sub(r"[^a-zA-Z0-9._-]+", "-", name.strip().lower()).strip("-")
    return s[:64] or f"batch-{datetime.now().strftime('%Y%m%d-%H%M%S')}"


def ensure_folder(state: dict, hint: str = "") -> str:
    if state.get("folder"):
        folder = state["folder"]
    else:
        kind = state.get("kind") or detect_kind(hint)
        sub = slugify(hint) if hint else f"inbox-{datetime.now().strftime('%Y%m%d-%H%M%S')}"
        folder = f"{kind}/{sub}"
        state["kind"] = kind
        state["folder"] = folder
        save_state(state)
    (WORKSPACE_DIR / "input" / folder).mkdir(parents=True, exist_ok=True)
    return folder


def download_tg_file(file_id: str, dest_dir: Path, fallback_name: str) -> Path:
    info = tg_call("getFile", {"file_id": file_id})
    remote_path = info["result"]["file_path"]
    safe_name = Path(fallback_name or remote_path).name
    safe_name = re.sub(r"[^\w.\- ()\[\]]+", "_", safe_name) or "attachment"
    dest = dest_dir / safe_name
    url = f"{TG_FILE_API}/{remote_path}"
    with urllib.request.urlopen(url, timeout=60) as resp:
        dest.write_bytes(resp.read())
    return dest


def run_agy(prompt: str, conv_id: str | None) -> tuple[str | None, str]:
    global CURRENT_PROC
    env = os.environ.copy()
    env["PATH"] = f"{Path(AGY_BIN).parent}:{env.get('PATH', '')}"
    env.update(load_dotenv(WORKSPACE_DIR / ".env"))

    cmd = [
        AGY_BIN,
        "--model", AGY_MODEL,
        "--effort", AGY_EFFORT,
        "--mode", "auto",
        "--dangerously-skip-permissions",
        "--output-format", "json",
    ]
    if conv_id:
        cmd += ["--resume", conv_id]
    cmd += [f"-p={prompt}"]

    proc = subprocess.Popen(
        cmd,
        cwd=str(WORKSPACE_DIR),
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    CURRENT_PROC = proc
    try:
        stdout, stderr = proc.communicate(timeout=AGY_TIMEOUT)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.communicate()
        return conv_id, f"Timed out after {AGY_TIMEOUT}s."
    finally:
        CURRENT_PROC = None

    raw = (stdout or "").strip()
    if proc.returncode != 0 and not raw:
        return conv_id, f"agy exited with {proc.returncode}: {(stderr or '').strip()[:1000]}"

    try:
        data = json.loads(raw.splitlines()[-1])
        new_cid = data.get("conversation_id") or conv_id
        reply = data.get("response") or data.get("error") or raw
        dur = data.get("duration_seconds")
        if dur is not None:
            reply = f"{reply.rstrip()}\n\n⏱ {dur:.1f}s ({AGY_MODEL})"
        return new_cid, reply
    except Exception:
        return conv_id, raw or (stderr or "").strip() or f"Exit code {proc.returncode}"


def execute_prompt(chat_id: int, user_prompt: str, is_initial: bool, folder: str | None) -> None:
    if not RUN_LOCK.acquire(blocking=False):
        send_msg(chat_id, "⏳ Another task is currently running. Wait for it to finish or send /cancel.")
        return
    try:
        with STATE_LOCK:
            state = load_state()
            conv_id = state.get("conversation_id")
            active_folder = folder or state.get("folder")

        if is_initial and not conv_id:
            target_dir = f"input/{active_folder}/"
            kind = state.get("kind") or ("finals" if (active_folder or "").startswith("finals/") else "practicals" if (active_folder or "").startswith("practicals/") else "inbox")
            guide_hint = (
                "Read `input/AI_GUIDE_FINALS.md` and `input/AI_GUIDE.md` first (this is a FINALS batch). "
                if kind == "finals"
                else "Read `input/AI_GUIDE.md` first. "
            )
            full_prompt = (
                f"Use the feed-schedule skill. {guide_hint}Process all files in `{target_dir}`. "
                f"User instructions: {user_prompt}\n\n"
                "IMPORTANT: Parse, validate, check for overlaps/duplicates/calendar mismatches, "
                "write batch.json, and run ONLY the DRY RUN against $API_URL. "
                "DO NOT publish yet — reply concisely with the dry-run summary and any questions/anomalies for confirmation."
            )
        else:
            full_prompt = user_prompt

        tg_call("sendChatAction", {"chat_id": chat_id, "action": "typing"})
        new_cid, reply = run_agy(full_prompt, conv_id)

        with STATE_LOCK:
            state = load_state()
            if new_cid:
                state["conversation_id"] = new_cid
            if active_folder:
                state["folder"] = active_folder
            save_state(state)

        kb = {"inline_keyboard": [[{"text": "🔄 Done / New Subject", "callback_data": "done"}]]}
        send_msg(chat_id, reply, reply_markup=kb)
    finally:
        RUN_LOCK.release()


def flush_pending(chat_id: int) -> None:
    global PENDING_FILES, PENDING_CAPTION
    with STATE_LOCK:
        files = list(PENDING_FILES)
        caption = PENDING_CAPTION
        PENDING_FILES.clear()
        PENDING_CAPTION = ""
        state = load_state()
        folder = state.get("folder")
        has_conv = bool(state.get("conversation_id"))

    if not files:
        return

    if caption and not has_conv:
        send_msg(chat_id, f"📥 Saved {len(files)} file(s) in input/{folder}/.\n⏳ Running dry-run with {AGY_MODEL}...")
        threading.Thread(target=execute_prompt, args=(chat_id, caption, True, folder), daemon=True).start()
    else:
        file_list = ", ".join(files)
        send_msg(
            chat_id,
            f"📎 Saved {len(files)} file(s) to input/{folder}/ ({file_list}).\n"
            "Forward more files, or reply with subject/instructions (e.g. 'Intro to Programming practical') to run dry-run.",
        )


def handle_status(chat_id: int) -> None:
    state = load_state()
    env = load_dotenv(WORKSPACE_DIR / ".env")
    api_url = env.get("API_URL", "(unset)")
    api_key = env.get("ADMIN_API_KEY", "")
    lines = [
        f"📂 Kind: {state.get('kind') or '(auto)'}",
        f"📁 Folder: input/{state.get('folder')}/" if state.get("folder") else "📁 Folder: (none)",
        f"💬 Conversation: {state.get('conversation_id') or '(none)'}",
        f"🤖 Model: {AGY_MODEL} (effort: {AGY_EFFORT})",
        f"🌐 API_URL: {api_url}",
    ]
    try:
        mem = subprocess.check_output(["free", "-m"], text=True).splitlines()[1].split()
        lines.append(f"🧠 RAM: {mem[2]} MiB used / {mem[1]} MiB total ({mem[6]} MiB avail)")
    except Exception:
        pass
    if api_url.startswith("http"):
        try:
            with urllib.request.urlopen(f"{api_url.rstrip('/')}/healthz", timeout=5) as r:
                lines.append(f"❤️ /healthz: {r.read().decode('utf-8').strip()}")
            if api_key:
                req = urllib.request.Request(
                    f"{api_url.rstrip('/')}/admin/v1/stats",
                    headers={"Authorization": f"Bearer {api_key}"},
                )
                with urllib.request.urlopen(req, timeout=5) as r:
                    st = json.loads(r.read().decode("utf-8"))
                    lines.append(
                        f"📊 Stats: {st.get('active_events')} events, "
                        f"{st.get('total_assignments')} assignments, "
                        f"{st.get('unique_students')} students"
                    )
        except Exception as exc:
            lines.append(f"⚠️ API check failed: {exc}")
    send_msg(chat_id, "\n".join(lines))


def handle_message(msg: dict) -> None:
    global DEBOUNCE_TIMER, PENDING_CAPTION
    from_id = (msg.get("from") or {}).get("id")
    chat_id = (msg.get("chat") or {}).get("id")
    if from_id != ALLOWED_USER_ID or chat_id is None:
        return

    text = (msg.get("text") or "").strip()
    caption = (msg.get("caption") or "").strip()
    doc = msg.get("document")
    photos = msg.get("photo")

    if text.startswith("/"):
        cmd, _, arg = text.partition(" ")
        cmd = cmd.split("@")[0].lower()
        if cmd in ("/start", "/help"):
            send_msg(
                chat_id,
                "Send or forward schedule files (PDF/XLSX/CSV) with a caption like:\n"
                "  Intro to Programming practical\n"
                "  Level 3 final\n\n"
                "Or forward multiple files first, then send instructions.\n"
                "Commands:\n"
                "  /mode <practical|final|midterm|quiz|inbox>\n"
                "  /new [kind] <name>  (e.g. /new final level3)\n"
                "  /status, /done, /cancel",
            )
        elif cmd in ("/mode", "/kind"):
            k = KIND_ALIASES.get(arg.strip().lower())
            if not k:
                send_msg(chat_id, "Usage: /mode <practical|final|midterm|quiz|inbox>")
            else:
                with STATE_LOCK:
                    st = load_state()
                    st["kind"] = k
                    save_state(st)
                send_msg(chat_id, f"📂 Active schedule kind set to: {k}")
        elif cmd == "/new":
            with STATE_LOCK:
                if DEBOUNCE_TIMER:
                    DEBOUNCE_TIMER.cancel()
                PENDING_FILES.clear()
                PENDING_CAPTION = ""
                parts = arg.strip().split(None, 1)
                if parts and parts[0].lower() in KIND_ALIASES:
                    kind = KIND_ALIASES[parts[0].lower()]
                    name = parts[1] if len(parts) > 1 else ""
                else:
                    kind = load_state().get("kind") or detect_kind(arg, fallback="inbox")
                    name = arg.strip()
                sub = slugify(name) if name else f"inbox-{datetime.now().strftime('%Y%m%d-%H%M%S')}"
                folder = f"{kind}/{sub}"
                (WORKSPACE_DIR / "input" / folder).mkdir(parents=True, exist_ok=True)
                save_state({"conversation_id": None, "folder": folder, "kind": kind})
            send_msg(chat_id, f"🆕 Started new folder input/{folder}/ (kind: {kind}). Forward your files now.")
        elif cmd in ("/done", "/reset"):
            with STATE_LOCK:
                if DEBOUNCE_TIMER:
                    DEBOUNCE_TIMER.cancel()
                PENDING_FILES.clear()
                PENDING_CAPTION = ""
                save_state({"conversation_id": None, "folder": None, "kind": None})
            send_msg(chat_id, "✅ Cleared active session. Ready for the next subject.")
        elif cmd == "/status":
            handle_status(chat_id)
        elif cmd == "/cancel":
            if CURRENT_PROC is not None:
                CURRENT_PROC.kill()
                send_msg(chat_id, "🛑 Killed running agy process.")
            else:
                send_msg(chat_id, "Nothing is currently running.")
        else:
            send_msg(chat_id, f"Unknown command: {cmd}")
        return

    if doc or photos:
        with STATE_LOCK:
            state = load_state()
            folder = ensure_folder(state, caption)
            dest_dir = WORKSPACE_DIR / "input" / folder
        try:
            if doc:
                saved = download_tg_file(doc["file_id"], dest_dir, doc.get("file_name") or "file")
            else:
                best = photos[-1]
                saved = download_tg_file(best["file_id"], dest_dir, f"photo_{best['file_unique_id']}.jpg")
        except Exception as exc:
            send_msg(chat_id, f"❌ Failed to download file: {exc}")
            return

        with STATE_LOCK:
            PENDING_FILES.append(saved.name)
            if caption:
                PENDING_CAPTION = f"{PENDING_CAPTION}\n{caption}".strip() if PENDING_CAPTION else caption
            if DEBOUNCE_TIMER:
                DEBOUNCE_TIMER.cancel()
            DEBOUNCE_TIMER = threading.Timer(3.0, flush_pending, args=(chat_id,))
            DEBOUNCE_TIMER.daemon = True
            DEBOUNCE_TIMER.start()
        return

    if text:
        with STATE_LOCK:
            if DEBOUNCE_TIMER:
                DEBOUNCE_TIMER.cancel()
                DEBOUNCE_TIMER = None
            PENDING_FILES.clear()
            PENDING_CAPTION = ""
            state = load_state()
            conv_id = state.get("conversation_id")
            folder = state.get("folder")

        if not conv_id and not folder:
            # Treat as raw pasted schedule text in a fresh folder
            kind = load_state().get("kind") or detect_kind(text, fallback="inbox")
            folder = f"{kind}/text-{datetime.now().strftime('%Y%m%d-%H%M%S')}"
            dest_dir = WORKSPACE_DIR / "input" / folder
            dest_dir.mkdir(parents=True, exist_ok=True)
            (dest_dir / "message.txt").write_text(text, encoding="utf-8")
            with STATE_LOCK:
                save_state({"conversation_id": None, "folder": folder, "kind": kind})
            send_msg(chat_id, f"📝 Saved message to input/{folder}/message.txt.\n⏳ Running dry-run with {AGY_MODEL}...")
            threading.Thread(target=execute_prompt, args=(chat_id, text, True, folder), daemon=True).start()
        elif not conv_id and folder:
            send_msg(chat_id, f"⏳ Running dry-run on input/{folder}/ with {AGY_MODEL}...")
            threading.Thread(target=execute_prompt, args=(chat_id, text, True, folder), daemon=True).start()
        else:
            send_msg(chat_id, f"⏳ Resuming session with {AGY_MODEL}...")
            threading.Thread(target=execute_prompt, args=(chat_id, text, False, folder), daemon=True).start()


def handle_callback(cb: dict) -> None:
    global DEBOUNCE_TIMER, PENDING_CAPTION
    from_id = (cb.get("from") or {}).get("id")
    msg = cb.get("message") or {}
    chat_id = (msg.get("chat") or {}).get("id")
    if from_id != ALLOWED_USER_ID or chat_id is None:
        return
    try:
        tg_call("answerCallbackQuery", {"callback_query_id": cb["id"]})
    except Exception:
        pass
    if cb.get("data") == "done":
        with STATE_LOCK:
            if DEBOUNCE_TIMER:
                DEBOUNCE_TIMER.cancel()
            PENDING_FILES.clear()
            PENDING_CAPTION = ""
            save_state({"conversation_id": None, "folder": None, "kind": None})
        send_msg(chat_id, "✅ Cleared active session. Ready for the next subject.")


def main() -> None:
    print(f"Starting schedule-bot (allowed={ALLOWED_USER_ID}, workspace={WORKSPACE_DIR})", flush=True)
    offset = 0
    while True:
        try:
            res = tg_call("getUpdates", {"offset": offset, "timeout": 30}, timeout=40)
            for upd in res.get("result", []):
                offset = upd["update_id"] + 1
                if upd.get("callback_query"):
                    handle_callback(upd["callback_query"])
                elif upd.get("message"):
                    handle_message(upd["message"])
        except urllib.error.HTTPError as exc:
            print(f"[HTTP error] {exc.code} {exc.reason}", flush=True)
            time.sleep(5)
        except Exception as exc:
            print(f"[poll error] {exc}", flush=True)
            time.sleep(5)


if __name__ == "__main__":
    main()
