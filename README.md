# UMS Schedule API

High-performance Go service providing student exam, quiz, midterm, final, practical, and project discussion schedules for **UMS Frontend v2.0+**.

Production domain: `https://ums-schedule-api.iaboelsoud.com`

## Features
- **Zero-DB-hit public reads:** Lock-free atomic in-memory snapshot (`student_id -> pre-marshaled JSON + ETag`) backed by SQLite (WAL mode).
- **Strict two-tier rate limiting:** Per-`(IP, student_id)` token bucket + per-IP distinct-ID anti-enumeration window, aware of Traefik (`X-Real-IP` / `X-Forwarded-For`).
- **Continuous incremental ingestion:** Idempotent JSON batch upserts (`POST /admin/v1/ingest`) with `?dry_run=true` diff preview, shorthand `students` lists, and detailed per-student `assignments` (`committee`, `seat`, `section`, `location`, `starts_at`, `note`).
- **7-day auto-removal:** Past events stay visible for 7 days, then are excluded immediately and purged hourly from SQLite.
- **Built-in Web Admin Dashboard:** Served directly from the Go binary at `/admin/` using the same `/admin/v1/*` back-office API.
- **v2-ready seams:** Clean repository interface, `AdminActor` context ready for year-scoped admins, and `year_tag` metadata on events.

## Quick Start (Local)

```bash
export ADMIN_API_KEY="dev-secret-key"
go run ./cmd/server
```

- Health check: `GET http://localhost:8080/healthz`
- Public endpoint: `GET http://localhost:8080/v1/students/2023170008/events`
- Web Admin Dashboard: `http://localhost:8080/admin/`

## Deployment (Coolify + Traefik)

1. Point Coolify at `ibrahim317/ums-schedule-api` using the `Dockerfile` build pack.
2. Set domain to `https://ums-schedule-api.iaboelsoud.com` and port to `8080`.
3. Add a **Persistent Storage** volume mounted at `/data`.
4. Set environment variables:
   - `ADMIN_API_KEY=<strong-random-secret>`
   - `DB_PATH=/data/schedule.db`
   - `TRUST_PROXY=true`
   - `DEFAULT_TIMEZONE=Africa/Cairo`
   - `RETENTION_DAYS=7`
5. Health check path: `/healthz`.

## API Reference

### Public API
- `GET /healthz`
- `GET /v1/students/{student_id}/events`
  - Student ID format: digits starting with 4-digit year + 2 college digits + variable student number (e.g. `2023170008`). Arabic-Indic digits are normalized automatically.
  - Supports `If-None-Match` → `304 Not Modified`.

### Back-Office Admin API
Authenticate with `Authorization: Bearer <ADMIN_API_KEY>` (or `X-API-Key: <ADMIN_API_KEY>`).

| Method | Path | Description |
| --- | --- | --- |
| `POST` | `/admin/v1/ingest?dry_run=true\|false` | Validate or commit a JSON schedule batch |
| `GET` | `/admin/v1/events?q=&type=&status=&year_tag=` | List events with student counts & expiry |
| `GET` | `/admin/v1/events/{id}` | Inspect an event and all assigned students |
| `PATCH` | `/admin/v1/events/{id}` | Quick-edit date, hall, committee, section, notes, or status (`active`/`cancelled`) |
| `DELETE` | `/admin/v1/events/{id}` | Hard delete event and cascade assignments |
| `DELETE` | `/admin/v1/events/{id}/assignments/{student_id}` | Remove a single student from an event |
| `GET` | `/admin/v1/students/{student_id}` | Inspect a student's resolved schedule (no rate limit) |
| `GET` | `/admin/v1/stats` | Operational stats & snapshot info |
| `POST` | `/admin/v1/maintenance/purge` | Manually trigger 7-day expired cleanup |

### Ingest Batch JSON Format

```json
{
  "events": [
    {
      "id": "2026-t1-algo-midterm",
      "title": "Algorithms Midterm",
      "type": "midterm",
      "course": "Algorithms",
      "starts_at": "2026-12-22T10:00:00+02:00",
      "ends_at": "2026-12-22T11:30:00+02:00",
      "year_tag": "2023",
      "notes": "Chapters 1 to 4",
      "replace_assignments": false,
      "assignments": [
        {
          "student_id": "2023170008",
          "committee": "Committee 3",
          "location": "Hall B",
          "seat": "14"
        }
      ]
    },
    {
      "id": "2026-t1-os-quiz2",
      "title": "OS Quiz 2",
      "type": "quiz",
      "course": "Operating Systems",
      "starts_at": "2026-12-24 09:00",
      "location": "Lab 2",
      "section": "Section 4",
      "students": ["2023170008", "2023170015"]
    }
  ]
}
```

Valid `type` values: `quiz`, `midterm`, `final`, `practical`, `discussion`, `deadline`, `other`.
Valid `status` values: `active`, `cancelled`.

#### Example `curl` Ingest

```bash
# 1) Dry run first
curl -X POST "https://ums-schedule-api.iaboelsoud.com/admin/v1/ingest?dry_run=true" \
  -H "Authorization: Bearer $ADMIN_API_KEY" \
  -H "Content-Type: application/json" \
  --data-binary @batch.json

# 2) Publish
curl -X POST "https://ums-schedule-api.iaboelsoud.com/admin/v1/ingest" \
  -H "Authorization: Bearer $ADMIN_API_KEY" \
  -H "Content-Type: application/json" \
  --data-binary @batch.json
```
