#!/usr/bin/env python3
"""Sync missing practical/discussion schedules from artifacts.mohassan.dev into ums-schedule-api.

Only known student_ids already present in ums-schedule-api's SQLite DB are matched
against data.json's salted SHA-256 index. Any subject already present in
ums-schedule-api (including aliases like HCI / SW Design Patterns) is skipped so
authoritative local data is never overwritten.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import sqlite3
import sys
import urllib.error
import urllib.request
from collections import defaultdict
from datetime import datetime, timedelta, timezone
from pathlib import Path

ARTIFACTS_DATA_URL = "https://artifacts.mohassan.dev/p/fcis-practicals-ye5d70/data.json"
CAIRO_TZ = timezone(timedelta(hours=2), name="Africa/Cairo")
YEAR = 2026

# Map artifacts subject names (lowercased) to canonical course names in ums-schedule-api
SUBJECT_ALIASES = {
    "human-computer interaction": "hci",
    "sw design pattern": "sw design patterns",
}


def load_dotenv(path: Path) -> dict[str, str]:
    env: dict[str, str] = {}
    if not path.exists():
        return env
    for line in path.read_text(encoding="utf-8").splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        env[k.strip()] = v.strip().strip('"').strip("'")
    return env


def norm_subject(name: str) -> str:
    low = re.sub(r"\s+", " ", name.strip().lower())
    return SUBJECT_ALIASES.get(low, low)


def slugify(text: str) -> str:
    s = text.lower().replace("&", "and")
    s = re.sub(r"[^a-z0-9]+", "-", s).strip("-")
    return s[:90]


def parse_time_12h(t_str: str) -> tuple[int, int]:
    t_str = t_str.strip().upper()
    for fmt in ("%I:%M %p", "%I %p"):
        try:
            dt = datetime.strptime(t_str, fmt)
            return dt.hour, dt.minute
        except ValueError:
            continue
    raise ValueError(f"Unrecognized time format: {t_str!r}")


def parse_window_or_slot(date_str: str, time_slot: str | None, window_str: str) -> tuple[datetime, datetime, str]:
    """Return (starts_at, ends_at, note) in Africa/Cairo (+02:00)."""
    note_parts: list[str] = []
    if date_str:
        day, month = map(int, date_str.split("/"))
    else:
        day, month = 19, 12
        note_parts.append("Not in the official day table: ask your class admins")

    start_hm = (9, 0)
    end_hm = (17, 0)

    if time_slot and time_slot != "PROJECT":
        parts = [p.strip() for p in time_slot.split("-")]
        if len(parts) == 2:
            start_hm = parse_time_12h(parts[0])
            end_hm = parse_time_12h(parts[1])
    else:
        win_disp = window_str.replace("-", "–") if window_str else ""
        if time_slot == "PROJECT":
            note_parts.append(f"Project discussion · no slot" + (f" · {win_disp}" if win_disp else ""))
        elif win_disp:
            note_parts.append(f"Slot not posted yet · {win_disp}")

        if window_str and "-" in window_str:
            parts = [p.strip() for p in window_str.split("-")]
            if len(parts) == 2:
                try:
                    start_hm = parse_time_12h(parts[0])
                    end_hm = parse_time_12h(parts[1])
                except ValueError:
                    pass

    starts_at = datetime(YEAR, month, day, start_hm[0], start_hm[1], tzinfo=CAIRO_TZ)
    ends_at = datetime(YEAR, month, day, end_hm[0], end_hm[1], tzinfo=CAIRO_TZ)
    if ends_at < starts_at:
        ends_at = starts_at
    return starts_at, ends_at, " | ".join(note_parts)


def fetch_artifacts_data(url: str) -> dict:
    req = urllib.request.Request(
        url,
        headers={
            "User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36",
            "Accept": "application/json",
        },
    )
    with urllib.request.urlopen(req, timeout=30) as resp:
        return json.load(resp)


def load_known_from_db(db_path: Path) -> tuple[set[str], list[str]]:
    conn = sqlite3.connect(str(db_path))
    cur = conn.cursor()
    cur.execute("SELECT DISTINCT course FROM events WHERE course != ''")
    existing_courses = {norm_subject(r[0]) for r in cur.fetchall()}

    cur.execute("SELECT DISTINCT student_id FROM event_assignments ORDER BY student_id")
    student_ids = [r[0] for r in cur.fetchall()]
    conn.close()
    return existing_courses, student_ids


def api_get_existing_courses(base_url: str, api_key: str) -> set[str] | None:
    req = urllib.request.Request(
        f"{base_url.rstrip('/')}/admin/v1/events",
        headers={"Authorization": f"Bearer {api_key}"},
    )
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            payload = json.load(resp)
        events = payload.get("events", [])
        return {norm_subject(e.get("course", "")) for e in events if e.get("course")}
    except Exception:
        return None


def post_ingest(base_url: str, api_key: str, batch: dict, dry_run: bool) -> dict:
    url = f"{base_url.rstrip('/')}/admin/v1/ingest?dry_run={'true' if dry_run else 'false'}"
    body = json.dumps(batch).encode("utf-8")
    req = urllib.request.Request(
        url,
        data=body,
        method="POST",
        headers={
            "Authorization": f"Bearer {api_key}",
            "Content-Type": "application/json",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return json.load(resp)
    except urllib.error.HTTPError as e:
        err_body = e.read().decode("utf-8", errors="replace")
        raise RuntimeError(f"HTTP {e.code} from {url}: {err_body}") from e


def build_batch(data: dict, known_ids: list[str], existing_courses: set[str]) -> tuple[dict, dict]:
    salt = data["salt"]
    subs = data["subs"]
    times = data["times"]
    ids_map = data["ids"]

    by_subject: dict[str, list[dict]] = defaultdict(list)
    skipped_subjects: set[str] = set()
    matched_students = 0

    for sid in known_ids:
        h = hashlib.sha256((salt + sid).encode("utf-8")).hexdigest()[:12]
        rec = ids_map.get(h)
        if not rec:
            continue
        matched_students += 1

        for s_idx, seat_num, date_str, t_idx in rec["e"]:
            parts = subs[s_idx].split("|")
            subj = parts[0].strip()
            room = parts[1].strip() if len(parts) > 1 else ""
            win = parts[2].strip() if len(parts) > 2 else ""

            if norm_subject(subj) in existing_courses:
                skipped_subjects.add(subj)
                continue

            time_slot = times[t_idx] if t_idx >= 0 else None
            starts_at, ends_at, note = parse_window_or_slot(date_str, time_slot, win)

            by_subject[subj].append({
                "student_id": sid,
                "starts_at": starts_at,
                "ends_at": ends_at,
                "location": room,
                "seat": str(seat_num),
                "note": note,
                "is_project": time_slot == "PROJECT",
            })

    events: list[dict] = []
    for subj in sorted(by_subject):
        items = by_subject[subj]
        all_project = all(x["is_project"] for x in items)
        ev_type = "discussion" if all_project else "practical"
        ev_id = f"2026-fall-{slugify(subj)}-{'discussion' if all_project else 'practical'}"
        title = f"{subj} Project Discussion" if all_project else f"{subj} Practical Exam"

        min_start = min(x["starts_at"] for x in items)
        max_end = max(x["ends_at"] for x in items)

        assignments = []
        for x in items:
            a: dict[str, str] = {
                "student_id": x["student_id"],
                "starts_at": x["starts_at"].isoformat(),
                "ends_at": x["ends_at"].isoformat(),
            }
            if x["location"]:
                a["location"] = x["location"]
            if x["seat"]:
                a["seat"] = x["seat"]
            if x["note"]:
                a["note"] = x["note"]
            assignments.append(a)

        events.append({
            "id": ev_id,
            "title": title,
            "type": ev_type,
            "course": subj,
            "starts_at": min_start.isoformat(),
            "ends_at": max_end.isoformat(),
            "replace_assignments": False,
            "assignments": assignments,
        })

    stats = {
        "known_students": len(known_ids),
        "matched_students": matched_students,
        "skipped_existing_subjects": sorted(skipped_subjects),
        "new_events": len(events),
        "total_assignments": sum(len(e["assignments"]) for e in events),
    }
    return {"events": events}, stats


def main() -> int:
    repo_root = Path(__file__).resolve().parent.parent
    dotenv = load_dotenv(repo_root / ".env")

    parser = argparse.ArgumentParser(description="Sync missing subjects from artifacts data.json into ums-schedule-api")
    parser.add_argument("--db", default=os.environ.get("DB_PATH") or dotenv.get("DB_PATH") or str(repo_root / "data" / "schedule.db"))
    parser.add_argument("--api-url", default=f"http://localhost:{os.environ.get('PORT') or dotenv.get('PORT') or '8080'}")
    parser.add_argument("--api-key", default=os.environ.get("ADMIN_API_KEY") or dotenv.get("ADMIN_API_KEY") or "")
    parser.add_argument("--out", default="", help="Optional path to write generated IngestBatch JSON")
    parser.add_argument("--apply", action="store_true", help="Commit changes via POST /admin/v1/ingest?dry_run=false (default is dry-run)")
    args = parser.parse_args()

    db_path = Path(args.db)
    if not db_path.is_absolute():
        db_path = repo_root / db_path

    db_courses, known_ids = load_known_from_db(db_path)
    api_courses = api_get_existing_courses(args.api_url, args.api_key) if args.api_key else None
    existing_courses = api_courses if api_courses is not None else db_courses

    data = fetch_artifacts_data(ARTIFACTS_DATA_URL)
    batch, stats = build_batch(data, known_ids, existing_courses)

    print(json.dumps(stats, indent=2))

    if args.out:
        Path(args.out).write_text(json.dumps(batch, indent=2), encoding="utf-8")
        print(f"Wrote batch JSON to {args.out}")

    if not batch["events"]:
        print("No missing subjects/events to ingest.")
        return 0

    if not args.api_key:
        print("ERROR: ADMIN_API_KEY not set in env or .env", file=sys.stderr)
        return 1

    res = post_ingest(args.api_url, args.api_key, batch, dry_run=not args.apply)
    print(json.dumps({
        "dry_run": res.get("dry_run"),
        "events_count": len(res.get("events", [])),
        "errors": res.get("errors", []),
        "warnings": res.get("warnings", []),
        "summary": [
            {
                "id": e.get("id"),
                "action": e.get("action"),
                "added": e.get("assignments_added"),
                "updated": e.get("assignments_updated"),
            }
            for e in res.get("events", [])
        ],
    }, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
