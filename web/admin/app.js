(() => {
  const SESSION_KEY = 'ums_schedule_admin_key';
  let apiKey = sessionStorage.getItem(SESSION_KEY) || '';
  let cachedEvents = [];
  let currentAssignmentsEvent = null;
  let toastTimer = null;

  const $ = (id) => document.getElementById(id);

  function showToast(msg) {
    const el = $('toast');
    el.textContent = msg;
    el.classList.remove('hidden');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.add('hidden'), 3200);
  }

  function escapeHTML(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function formatDate(iso) {
    if (!iso) return '—';
    const d = new Date(iso);
    if (isNaN(d.getTime())) return iso;
    return d.toLocaleString(undefined, {
      year: 'numeric', month: 'short', day: '2-digit',
      hour: '2-digit', minute: '2-digit'
    });
  }

  async function api(path, options = {}) {
    const res = await fetch(path, {
      ...options,
      headers: {
        'Authorization': `Bearer ${apiKey}`,
        ...(options.body ? { 'Content-Type': 'application/json' } : {}),
        ...(options.headers || {})
      }
    });
    const text = await res.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch { data = { message: text }; }
    if (res.status === 401) {
      lockDashboard('Session expired or invalid API key.');
      throw new Error('Unauthorized');
    }
    return { ok: res.ok, status: res.status, data };
  }

  function lockDashboard(errMsg = '') {
    apiKey = '';
    sessionStorage.removeItem(SESSION_KEY);
    $('app-screen').classList.add('hidden');
    $('auth-screen').classList.remove('hidden');
    $('api-key-input').value = '';
    if (errMsg) {
      $('auth-error').textContent = errMsg;
      $('auth-error').classList.remove('hidden');
    } else {
      $('auth-error').classList.add('hidden');
    }
  }

  async function unlockDashboard(key) {
    apiKey = key.trim();
    const res = await fetch('/admin/v1/stats', {
      headers: { 'Authorization': `Bearer ${apiKey}` }
    });
    if (!res.ok) {
      apiKey = '';
      $('auth-error').textContent = res.status === 401 ? 'Invalid ADMIN_API_KEY.' : `Server error (${res.status})`;
      $('auth-error').classList.remove('hidden');
      return;
    }
    sessionStorage.setItem(SESSION_KEY, apiKey);
    $('auth-error').classList.add('hidden');
    $('auth-screen').classList.add('hidden');
    $('app-screen').classList.remove('hidden');
    const stats = await res.json();
    renderStats(stats);
    await loadEvents();
  }

  function renderStats(st) {
    $('stat-active').textContent = st.active_events ?? 0;
    $('stat-cancelled').textContent = st.cancelled_events ?? 0;
    $('stat-assignments').textContent = st.total_assignments ?? 0;
    $('stat-students').textContent = st.unique_students ?? 0;
    $('meta-subtitle').textContent =
      `TZ: ${st.default_timezone} · Retention: ${st.retention_days}d · Snapshot: ${formatDate(st.snapshot_built_at)}`;
  }

  async function refreshAll() {
    const [stRes] = await Promise.all([api('/admin/v1/stats'), loadEvents()]);
    if (stRes.ok) renderStats(stRes.data);
  }

  // --- Tabs ---
  document.querySelectorAll('.tab-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      document.querySelectorAll('.tab-btn').forEach((b) => b.classList.remove('active'));
      document.querySelectorAll('.tab-panel').forEach((p) => p.classList.add('hidden'));
      btn.classList.add('active');
      $(`tab-${btn.dataset.tab}`).classList.remove('hidden');
    });
  });

  // --- Auth Form ---
  $('auth-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    await unlockDashboard($('api-key-input').value);
  });

  $('btn-logout').addEventListener('click', () => lockDashboard());
  $('btn-refresh-all').addEventListener('click', async () => {
    await refreshAll();
    showToast('Dashboard refreshed');
  });

  $('btn-purge').addEventListener('click', async () => {
    const { ok, data } = await api('/admin/v1/maintenance/purge', { method: 'POST' });
    if (ok) {
      showToast(`Cleanup complete: ${data.purged_rows} expired row(s) purged`);
      await refreshAll();
    }
  });

  $('btn-backup-sqlite').addEventListener('click', async () => {
    const btn = $('btn-backup-sqlite');
    btn.disabled = true;
    try {
      const res = await fetch('/admin/v1/backup/sqlite', {
        headers: { 'Authorization': `Bearer ${apiKey}` }
      });
      if (res.status === 401) {
        lockDashboard('Session expired or invalid API key.');
        return;
      }
      if (!res.ok) {
        const txt = await res.text();
        showToast(`Backup failed: ${txt || res.status}`);
        return;
      }
      const disp = res.headers.get('Content-Disposition') || '';
      const m = disp.match(/filename="([^"]+)"/);
      const filename = m ? m[1] : `ums-schedule-backup.sqlite`;
      const blob = await res.blob();
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = filename;
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
      showToast(`Downloaded ${filename}`);
    } catch (err) {
      showToast(`Backup failed: ${err.message}`);
    } finally {
      btn.disabled = false;
    }
  });

  $('import-sqlite-file').addEventListener('change', async (e) => {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;
    if (!confirm(`Import "${file.name}"?\n\nThis will REPLACE all current events and student assignments in this database.`)) {
      return;
    }
    const form = new FormData();
    form.append('file', file);
    showToast(`Importing ${file.name}...`);
    try {
      const res = await fetch('/admin/v1/import/sqlite', {
        method: 'POST',
        headers: { 'Authorization': `Bearer ${apiKey}` },
        body: form
      });
      if (res.status === 401) {
        lockDashboard('Session expired or invalid API key.');
        return;
      }
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        showToast(`Import failed: ${data.message || res.status}`);
        return;
      }
      showToast(`Imported ${data.events} event(s) and ${data.assignments} assignment(s)`);
      await refreshAll();
    } catch (err) {
      showToast(`Import failed: ${err.message}`);
    }
  });

  // --- Ingest ---
  const sampleBatch = {
    events: [
      {
        id: '2026-t1-algo-midterm',
        title: 'Algorithms Midterm',
        type: 'midterm',
        course: 'Algorithms',
        starts_at: '2026-12-22T10:00:00+02:00',
        ends_at: '2026-12-22T11:30:00+02:00',
        year_tag: '2023',
        notes: 'Chapters 1 to 4 — bring university ID',
        assignments: [
          { student_id: '2023170008', committee: 'Committee 3', location: 'Hall B', seat: '14' },
          { student_id: '2023170009', committee: 'Committee 3', location: 'Hall B', seat: '15' }
        ]
      },
      {
        id: '2026-t1-os-quiz2',
        title: 'OS Quiz 2',
        type: 'quiz',
        course: 'Operating Systems',
        starts_at: '2026-12-24 09:00',
        location: 'Lab 2',
        section: 'Section 4',
        year_tag: '2023',
        students: ['2023170008', '2023170015']
      }
    ]
  };

  $('btn-sample').addEventListener('click', () => {
    $('ingest-json').value = JSON.stringify(sampleBatch, null, 2);
  });

  $('btn-format').addEventListener('click', () => {
    try {
      const parsed = JSON.parse($('ingest-json').value);
      $('ingest-json').value = JSON.stringify(parsed, null, 2);
    } catch (err) {
      showToast(`Invalid JSON: ${err.message}`);
    }
  });

  $('ingest-file').addEventListener('change', async (e) => {
    const file = e.target.files?.[0];
    if (!file) return;
    $('ingest-json').value = await file.text();
    e.target.value = '';
    showToast(`Loaded ${file.name}`);
  });

  const dropZone = $('drop-zone');
  ['dragenter', 'dragover'].forEach((ev) => {
    dropZone.addEventListener(ev, (e) => { e.preventDefault(); dropZone.classList.add('dragover'); });
  });
  ['dragleave', 'drop'].forEach((ev) => {
    dropZone.addEventListener(ev, (e) => { e.preventDefault(); dropZone.classList.remove('dragover'); });
  });
  dropZone.addEventListener('drop', async (e) => {
    const file = e.dataTransfer?.files?.[0];
    if (!file) return;
    $('ingest-json').value = await file.text();
    showToast(`Loaded ${file.name}`);
  });

  async function runIngest(dryRun) {
    const raw = $('ingest-json').value.trim();
    const out = $('ingest-result');
    if (!raw) {
      out.innerHTML = `<div class="alert error">Paste or upload a JSON batch first.</div>`;
      out.classList.remove('hidden');
      return;
    }
    try {
      JSON.parse(raw);
    } catch (err) {
      out.innerHTML = `<div class="alert error">JSON syntax error: ${escapeHTML(err.message)}</div>`;
      out.classList.remove('hidden');
      return;
    }

    $('btn-dry-run').disabled = true;
    $('btn-publish').disabled = true;
    try {
      const { ok, data } = await api(`/admin/v1/ingest?dry_run=${dryRun}`, {
        method: 'POST',
        body: raw
      });
      renderIngestResult(data, ok);
      if (ok && !dryRun) {
        showToast('Batch published & snapshot updated');
        await refreshAll();
      }
    } finally {
      $('btn-dry-run').disabled = false;
      $('btn-publish').disabled = false;
    }
  }

  function renderIngestResult(data, ok) {
    const out = $('ingest-result');
    out.classList.remove('hidden');
    if (!data) {
      out.innerHTML = `<div class="alert error">Unexpected empty response.</div>`;
      return;
    }

    let html = '';
    if (!ok || (data.errors && data.errors.length)) {
      const errs = (data.errors || [data.message || 'Validation failed'])
        .map((e) => `<li>${escapeHTML(e)}</li>`).join('');
      html += `<div class="alert error"><strong>Validation failed:</strong><ul>${errs}</ul></div>`;
    } else {
      const label = data.dry_run ? 'Dry Run Passed — No changes written yet' : 'Batch Published Successfully';
      html += `<div class="alert success"><strong>${label}</strong></div>`;
      html += `
        <div class="summary-pills">
          <div class="pill">Events Created: <strong>${data.events_created}</strong></div>
          <div class="pill">Events Updated: <strong>${data.events_updated}</strong></div>
          <div class="pill">Assignments Added: <strong>${data.assignments_added}</strong></div>
          <div class="pill">Assignments Updated: <strong>${data.assignments_updated}</strong></div>
          <div class="pill">Assignments Removed: <strong>${data.assignments_removed}</strong></div>
        </div>`;

      if (data.events && data.events.length) {
        const rows = data.events.map((ev) => `
          <tr>
            <td><code>${escapeHTML(ev.event_id)}</code></td>
            <td>${escapeHTML(ev.title)}</td>
            <td><span class="badge active">${escapeHTML(ev.action)}</span></td>
            <td>${ev.assignments_received} (+${ev.assignments_added} / ~${ev.assignments_updated} / -${ev.assignments_removed})</td>
          </tr>`).join('');
        html += `<div class="table-wrap"><table><thead><tr><th>Event ID</th><th>Title</th><th>Action</th><th>Assignments</th></tr></thead><tbody>${rows}</tbody></table></div>`;
      }
    }

    if (data.warnings && data.warnings.length) {
      const warns = data.warnings.map((w) => `<li>${escapeHTML(w)}</li>`).join('');
      html += `<div class="alert warn"><strong>Warnings (${data.warnings.length}):</strong><ul>${warns}</ul></div>`;
    }
    out.innerHTML = html;
  }

  $('btn-dry-run').addEventListener('click', () => runIngest(true));
  $('btn-publish').addEventListener('click', () => runIngest(false));

  // --- Events Manager ---
  async function loadEvents() {
    const params = new URLSearchParams();
    if ($('filter-q').value.trim()) params.set('q', $('filter-q').value.trim());
    if ($('filter-type').value) params.set('type', $('filter-type').value);
    if ($('filter-status').value) params.set('status', $('filter-status').value);
    if ($('filter-year').value.trim()) params.set('year_tag', $('filter-year').value.trim());

    const { ok, data } = await api(`/admin/v1/events?${params.toString()}`);
    if (!ok) return;
    cachedEvents = data.events || [];
    renderEventsTable(cachedEvents);
  }

  function renderEventsTable(events) {
    const tbody = $('events-tbody');
    if (!events.length) {
      tbody.innerHTML = `<tr><td colspan="7" class="empty-cell">No events found.</td></tr>`;
      return;
    }

    tbody.innerHTML = events.map((ev) => {
      const details = [
        ev.location && `Loc: ${escapeHTML(ev.location)}`,
        ev.committee && `Comm: ${escapeHTML(ev.committee)}`,
        ev.section && `Sec: ${escapeHTML(ev.section)}`,
        ev.year_tag && `Year: ${escapeHTML(ev.year_tag)}`
      ].filter(Boolean).join(' · ') || '—';

      const toggleLabel = ev.status === 'cancelled' ? 'Restore' : 'Cancel';
      return `
        <tr>
          <td>
            <strong>${escapeHTML(ev.title)}</strong>
            <div class="muted small"><code>${escapeHTML(ev.id)}</code>${ev.course ? ' · ' + escapeHTML(ev.course) : ''}</div>
          </td>
          <td><span class="badge type-${escapeHTML(ev.type)}">${escapeHTML(ev.type)}</span></td>
          <td>
            ${formatDate(ev.starts_at)}
            <div class="muted small">Purges: ${formatDate(ev.expires_at)}</div>
          </td>
          <td class="small">${details}</td>
          <td><strong>${ev.student_count}</strong></td>
          <td><span class="badge ${escapeHTML(ev.status)}">${escapeHTML(ev.status)}</span></td>
          <td class="right">
            <div class="btn-row" style="justify-content:flex-end">
              <button class="btn ghost sm" data-action="students" data-id="${escapeHTML(ev.id)}">Students</button>
              <button class="btn ghost sm" data-action="edit" data-id="${escapeHTML(ev.id)}">Edit</button>
              <button class="btn ghost sm" data-action="toggle" data-id="${escapeHTML(ev.id)}">${toggleLabel}</button>
              <button class="btn danger-ghost sm" data-action="delete" data-id="${escapeHTML(ev.id)}">Delete</button>
            </div>
          </td>
        </tr>`;
    }).join('');
  }

  ['filter-q', 'filter-year'].forEach((id) => {
    let t;
    $(id).addEventListener('input', () => { clearTimeout(t); t = setTimeout(loadEvents, 250); });
  });
  ['filter-type', 'filter-status'].forEach((id) => $(id).addEventListener('change', loadEvents));

  $('events-tbody').addEventListener('click', async (e) => {
    const btn = e.target.closest('button[data-action]');
    if (!btn) return;
    const { action, id } = btn.dataset;
    const ev = cachedEvents.find((x) => x.id === id);

    if (action === 'edit' && ev) {
      openEditModal(ev);
    } else if (action === 'students') {
      await openAssignmentsModal(id);
    } else if (action === 'toggle' && ev) {
      const nextStatus = ev.status === 'cancelled' ? 'active' : 'cancelled';
      const { ok } = await api(`/admin/v1/events/${encodeURIComponent(id)}`, {
        method: 'PATCH',
        body: JSON.stringify({ status: nextStatus })
      });
      if (ok) {
        showToast(`Event marked ${nextStatus}`);
        await refreshAll();
      }
    } else if (action === 'delete') {
      if (!confirm(`Permanently delete event "${id}" and all its student assignments?`)) return;
      const { ok } = await api(`/admin/v1/events/${encodeURIComponent(id)}`, { method: 'DELETE' });
      if (ok) {
        showToast('Event deleted');
        await refreshAll();
      }
    }
  });

  // --- Edit Modal ---
  function openEditModal(ev) {
    $('edit-id').value = ev.id;
    $('edit-event-id-label').textContent = ev.id;
    $('edit-title').value = ev.title || '';
    $('edit-type').value = ev.type || 'other';
    $('edit-course').value = ev.course || '';
    $('edit-year-tag').value = ev.year_tag || '';
    $('edit-starts-at').value = ev.starts_at || '';
    $('edit-ends-at').value = ev.ends_at || '';
    $('edit-location').value = ev.location || '';
    $('edit-committee').value = ev.committee || '';
    $('edit-section').value = ev.section || '';
    $('edit-status').value = ev.status || 'active';
    $('edit-notes').value = ev.notes || '';
    $('edit-error').classList.add('hidden');
    $('edit-modal').classList.remove('hidden');
  }

  $('edit-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const id = $('edit-id').value;
    const payload = {
      title: $('edit-title').value,
      type: $('edit-type').value,
      course: $('edit-course').value,
      year_tag: $('edit-year-tag').value,
      starts_at: $('edit-starts-at').value,
      ends_at: $('edit-ends-at').value,
      location: $('edit-location').value,
      committee: $('edit-committee').value,
      section: $('edit-section').value,
      status: $('edit-status').value,
      notes: $('edit-notes').value
    };
    const { ok, data } = await api(`/admin/v1/events/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(payload)
    });
    if (!ok) {
      $('edit-error').textContent = data?.message || 'Failed to save changes';
      $('edit-error').classList.remove('hidden');
      return;
    }
    $('edit-modal').classList.add('hidden');
    showToast('Event updated');
    await refreshAll();
  });

  // --- Assignments Modal ---
  async function openAssignmentsModal(eventID) {
    const { ok, data } = await api(`/admin/v1/events/${encodeURIComponent(eventID)}`);
    if (!ok) return;
    currentAssignmentsEvent = data;
    $('assign-modal-title').textContent = `${data.title} — Students (${data.assignments.length})`;
    $('assign-modal-sub').textContent = `${data.id} · ${formatDate(data.starts_at)}`;
    $('assign-search').value = '';
    renderAssignmentsRows(data.assignments);
    $('assignments-modal').classList.remove('hidden');
  }

  function renderAssignmentsRows(list) {
    const tbody = $('assign-tbody');
    if (!list.length) {
      tbody.innerHTML = `<tr><td colspan="8" class="empty-cell">No students assigned.</td></tr>`;
      return;
    }
    tbody.innerHTML = list.map((a) => `
      <tr>
        <td><code>${escapeHTML(a.student_id)}</code></td>
        <td class="small">${a.starts_at ? formatDate(a.starts_at) : '—'}</td>
        <td class="small">${escapeHTML(a.location || '—')}</td>
        <td class="small">${escapeHTML(a.committee || '—')}</td>
        <td class="small">${escapeHTML(a.seat || '—')}</td>
        <td class="small">${escapeHTML(a.section || '—')}</td>
        <td class="small">${escapeHTML(a.note || '—')}</td>
        <td class="right">
          <button class="btn danger-ghost sm" data-remove-sid="${escapeHTML(a.student_id)}">Remove</button>
        </td>
      </tr>`).join('');
  }

  $('assign-search').addEventListener('input', () => {
    if (!currentAssignmentsEvent) return;
    const q = $('assign-search').value.trim().toLowerCase();
    const filtered = currentAssignmentsEvent.assignments.filter((a) =>
      [a.student_id, a.location, a.committee, a.seat, a.section, a.note]
        .some((v) => String(v || '').toLowerCase().includes(q))
    );
    renderAssignmentsRows(filtered);
  });

  $('assign-tbody').addEventListener('click', async (e) => {
    const btn = e.target.closest('button[data-remove-sid]');
    if (!btn || !currentAssignmentsEvent) return;
    const sid = btn.dataset.removeSid;
    if (!confirm(`Remove student ${sid} from "${currentAssignmentsEvent.id}"?`)) return;
    const { ok } = await api(
      `/admin/v1/events/${encodeURIComponent(currentAssignmentsEvent.id)}/assignments/${encodeURIComponent(sid)}`,
      { method: 'DELETE' }
    );
    if (ok) {
      showToast(`Removed ${sid}`);
      await openAssignmentsModal(currentAssignmentsEvent.id);
      await refreshAll();
    }
  });

  // Close modals
  document.querySelectorAll('[data-close]').forEach((el) => {
    el.addEventListener('click', () => $(el.dataset.close).classList.add('hidden'));
  });

  // --- Student Inspector ---
  $('student-lookup-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    const sid = $('student-id-input').value.trim();
    const out = $('student-result');
    out.classList.remove('hidden');

    const { ok, data } = await api(`/admin/v1/students/${encodeURIComponent(sid)}`);
    if (!ok) {
      out.innerHTML = `<div class="alert error">${escapeHTML(data?.message || 'Lookup failed')}</div>`;
      return;
    }

    const events = data.events || [];
    if (!events.length) {
      out.innerHTML = `<div class="alert warn">No active events found for student <code>${escapeHTML(data.student_id)}</code>.</div>`;
      return;
    }

    const cards = events.map((ev) => `
      <div class="event-card ${ev.status === 'cancelled' ? 'cancelled' : ''}">
        <div class="event-card-top">
          <div>
            <strong>${escapeHTML(ev.title)}</strong>
            ${ev.course ? `<span class="muted small"> · ${escapeHTML(ev.course)}</span>` : ''}
          </div>
          <div class="btn-row">
            <span class="badge type-${escapeHTML(ev.type)}">${escapeHTML(ev.type)}</span>
            <span class="badge ${escapeHTML(ev.status)}">${escapeHTML(ev.status)}</span>
          </div>
        </div>
        <div class="event-card-meta">
          <span>When: <strong>${formatDate(ev.starts_at)}${ev.ends_at ? ' → ' + formatDate(ev.ends_at) : ''}</strong></span>
          ${ev.location ? `<span>Location: <strong>${escapeHTML(ev.location)}</strong></span>` : ''}
          ${ev.committee ? `<span>Committee: <strong>${escapeHTML(ev.committee)}</strong></span>` : ''}
          ${ev.seat ? `<span>Seat: <strong>${escapeHTML(ev.seat)}</strong></span>` : ''}
          ${ev.section ? `<span>Section: <strong>${escapeHTML(ev.section)}</strong></span>` : ''}
        </div>
        ${ev.notes ? `<div class="small muted" style="margin-top:8px;white-space:pre-line">${escapeHTML(ev.notes)}</div>` : ''}
      </div>`).join('');

    out.innerHTML = `
      <div class="muted small" style="margin-bottom:10px">
        Student <code>${escapeHTML(data.student_id)}</code> · ${events.length} event(s) · Snapshot: ${formatDate(data.generated_at)}
      </div>
      <div class="event-cards">${cards}</div>`;
  });

  // Auto-unlock if key is in sessionStorage
  if (apiKey) {
    unlockDashboard(apiKey);
  }
})();
