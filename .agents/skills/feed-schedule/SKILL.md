---
name: feed-schedule
description: >-
  Use this skill whenever the user wants to ingest, parse, validate, dry-run,
  or publish university exam/discussion/deadline schedules (PDF, XLSX, CSV,
  images, or raw text) in `input/` into `ums-schedule-api`.
---

# Feed University Schedules into `ums-schedule-api`

Follow this runbook whenever raw university schedule files are placed in `input/<kind>/<subject>/`:
- `input/practicals/<subject>/` — Practicals & project discussions (see [AI_GUIDE.md](../../../input/AI_GUIDE.md))
- `input/finals/<cohort>/` — Final exams master schedule + `students_for_subject/` PDFs (see [AI_GUIDE_FINALS.md](../../../input/AI_GUIDE_FINALS.md))
- `input/midterms/<subject>/`, `input/quizzes/<subject>/`, `input/inbox/<batch>/` — Other exam types or ad-hoc uploads

> **Privacy Rule (Strict):** NEVER store or send student names (PII) in `notes`, `note`, or any field of `batch.json`. Only send `student_id` and schedule details.

## 1. Environment & Target API

Read `API_URL` and `ADMIN_API_KEY` from `.env` (or environment variables) — never hardcode or echo `ADMIN_API_KEY`:
- Default local: `http://localhost:8080`
- Production: `https://ums-schedule-api.iaboelsoud.com`

Always check existing events before generating `batch.json` so updates reuse the exact same `event.id`:
```bash
set -a && [ -f .env ] && . ./.env && set +a
curl -sS "$API_URL/admin/v1/events" -H "Authorization: Bearer $ADMIN_API_KEY"
```

## 2. Inspect & Parse Input Files

Inspect all files in `input/<subject>/`:
- **PDFs (especially Arabic RTL or multi-column tables):** NEVER trust plain `pdftotext` alone because RTL bidi markers shift seat/row numbers across lines. Always extract with bounding-box coordinates (`pdftotext -bbox file.pdf -` parsed with Python's `xml.etree.ElementTree`), strip bidi control characters (`\u202a-\u202e\u200b\u200e\u200f`), and group tokens by `(page, Y-row, X-column)`.
- **Excel (`.xlsx`):** Use `openpyxl` if installed, or stdlib `zipfile` + `xml.etree.ElementTree` (handling both `sharedStrings.xml` `t="s"` and `inlineStr` `<is>`, and forward-filling merged date/time/TA cells).
- **12-hour times without AM/PM:** Standard university hours: `8:00–11:59` → AM (`08:00–11:59`), `12:00–7:59` → PM (`12:00–19:59`).
- **Dates missing the year:** Infer from term header (`Fall 2026-2027` → Dec 2026 / Jan 2027) and verify `datetime.date.strftime("%A")` matches the weekday in the document. Use Cairo offset `+02:00` (`+03:00` during Egypt DST).

For full API schema and field reference, see [AI_GUIDE.md](../../../input/AI_GUIDE.md).

## 3. Mandatory Validation & Anomaly Checks

Write `input/<subject>/batch.json` (and optionally `parse.py`) and assert all of the following before calling the API:
1. All `student_id`s are ASCII digits matching `^20\d{2}\d{2}\d{1,10}$` (convert Arabic-Indic `٠-٩` to `0-9`).
2. Contiguous seat check (if seats are numbered `1..N`, confirm zero missing rows).
3. **Overlap / Duplicate check:** Flag any student assigned to two different time slots, overlapping seat ranges, or range end numbers past the last row.
4. **Calendar check:** Every parsed date matches the weekday written in the source document.

> **STOP RULE:** If you find ANY overlap, duplicate conflict, missing student, missing date/location ambiguity, or weekday mismatch, **STOP and report it clearly to the user before publishing**. Never silently guess.

## 4. Dry Run (Mandatory)

```bash
curl -sS -X POST "$API_URL/admin/v1/ingest?dry_run=true" \
  -H "Authorization: Bearer $ADMIN_API_KEY" \
  -H "Content-Type: application/json" \
  --data-binary @"input/<subject>/batch.json" | python3 -m json.tool
```

Present the dry-run summary (`events_created`, `events_updated`, `assignments_added`, `assignments_updated`, `warnings`, `errors`) and wait for user confirmation before publishing.

## 5. Publish & Spot-Check (Only After Confirmation)

1. Publish:
   ```bash
   curl -sS -X POST "$API_URL/admin/v1/ingest" \
     -H "Authorization: Bearer $ADMIN_API_KEY" \
     -H "Content-Type: application/json" \
     --data-binary @"input/<subject>/batch.json" | python3 -m json.tool
   ```
2. Spot-check at least **3 real students** (first, middle, last, plus any boundary/edge-case student) via:
   ```bash
   curl -sS "$API_URL/admin/v1/students/<STUDENT_ID>" \
     -H "Authorization: Bearer $ADMIN_API_KEY" | python3 -m json.tool
   ```
   Verify `starts_at`, `ends_at`, `location`, `seat`, `committee`, `section`, and `notes` match the source files 100%.
