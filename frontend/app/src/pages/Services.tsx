// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

import { useMemo, useRef, useState, type KeyboardEvent } from 'react';
import {
  getServices,
  isEnablementName,
  isOperableName,
  type Capability,
  type ServiceAction,
  type Unit,
} from '../api';
import { LiveIndicator, StatusIndicator } from '../ui';
import { DataTable } from '../DataTable';
import { explain, useData } from '../useData';
import { ServiceActionDialog, type AnyAction } from './ServiceActionDialog';
import { SocketsView, TimersView } from './TimersSockets';
import { UnitDetailPanel } from './UnitDetailPanel';
import { UnitLogsPanel } from './UnitLogsPanel';

type View = 'units' | 'timers' | 'sockets';
const views: { id: View; label: string }[] = [
  { id: 'units', label: 'Units' },
  { id: 'timers', label: 'Timers' },
  { id: 'sockets', label: 'Sockets' },
];

/** WAI-ARIA tabs (HCIS Tabs): arrow keys, Home and End move between tabs. */
function ViewTabs({ view, onChange }: { view: View; onChange: (v: View) => void }) {
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  const onKey = (e: KeyboardEvent, i: number) => {
    const n = views.length;
    const next =
      e.key === 'ArrowRight'
        ? (i + 1) % n
        : e.key === 'ArrowLeft'
          ? (i - 1 + n) % n
          : e.key === 'Home'
            ? 0
            : e.key === 'End'
              ? n - 1
              : -1;
    if (next < 0) return;
    e.preventDefault();
    const v = views[next];
    if (!v) return;
    onChange(v.id);
    refs.current[next]?.focus();
  };
  return (
    <div className="tabs" role="tablist" aria-label="Unit views">
      {views.map((v, i) => (
        <button
          key={v.id}
          ref={(el) => {
            refs.current[i] = el;
          }}
          type="button"
          role="tab"
          id={`tab-${v.id}`}
          aria-selected={view === v.id}
          aria-controls={`panel-${v.id}`}
          tabIndex={view === v.id ? 0 : -1}
          onClick={() => onChange(v.id)}
          onKeyDown={(e) => onKey(e, i)}
        >
          {v.label}
        </button>
      ))}
    </div>
  );
}

type Filter = 'all' | 'running' | 'failed' | 'inactive';

const filters: { id: Filter; label: string }[] = [
  { id: 'all', label: 'All' },
  { id: 'running', label: 'Running' },
  { id: 'failed', label: 'Failed' },
  { id: 'inactive', label: 'Inactive' },
];

function matches(u: Unit, f: Filter): boolean {
  switch (f) {
    case 'running':
      return u.active === 'active';
    case 'failed':
      return u.active === 'failed';
    case 'inactive':
      return u.active === 'inactive';
    default:
      return true;
  }
}

function tone(u: Unit): 'ok' | 'warn' | 'crit' | 'idle' {
  if (u.active === 'failed') return 'crit';
  if (u.active === 'active') return 'ok';
  if (u.active === 'activating' || u.active === 'deactivating' || u.active === 'reloading') return 'warn';
  return 'idle';
}

/** Focus a unit's name in the table: stable across list refreshes, unlike its buttons. */
function focusUnit(unit: string) {
  for (const el of document.querySelectorAll<HTMLElement>('[data-unit]')) {
    if (el.dataset.unit === unit) {
      el.focus();
      return;
    }
  }
  document.getElementById('main')?.focus();
}

/** Which verbs to offer for a unit's current state (the broker decides what is allowed). */
function actionsFor(u: Unit): ServiceAction[] {
  if (u.active === 'active' || u.active === 'reloading') return ['restart', 'stop'];
  if (u.active === 'activating' || u.active === 'deactivating') return [];
  return ['start'];
}

const actionLabel: Record<ServiceAction, string> = { start: 'Start', stop: 'Stop', restart: 'Restart' };

/** Boot-time change offered for a unit's installed state (the broker decides). */
function bootActionFor(u: Unit): 'enable' | 'disable' | null {
  if (u.unit_file_state === 'disabled') return 'enable';
  if (u.unit_file_state === 'enabled') return 'disable';
  return null;
}

export function Services({
  onUnauthorized,
  logs,
  files,
  csrf = '',
  stepUpUntil = null,
  auditAvailable = false,
}: {
  onUnauthorized: () => void;
  logs?: Capability | undefined;
  /** services.files: unit-file contents (separate from services.logs). */
  files?: Capability | undefined;
  csrf?: string;
  stepUpUntil?: string | null;
  auditAvailable?: boolean;
}) {
  const { data, error, live, reload } = useData(getServices, { intervalMs: 15_000, onUnauthorized });
  const [op, setOp] = useState<{ unit: string; action: AnyAction } | null>(null);
  const [view, setView] = useState<View>('units');
  const [detailUnit, setDetailUnit] = useState<string | null>(null);
  const [stepUp, setStepUp] = useState<string | null>(stepUpUntil);
  const [filter, setFilter] = useState<Filter>('all');
  const [type, setType] = useState('service');
  const [q, setQ] = useState('');
  const [showMissing, setShowMissing] = useState(false);
  const [logUnit, setLogUnit] = useState<string | null>(null);
  const logsUsable = logs?.status === 'available' || logs?.status === 'degraded';
  const filesUsable = files?.status === 'available' || files?.status === 'degraded';

  const types = useMemo(() => [...new Set((data?.units ?? []).map((u) => u.type))].sort(), [data]);
  const shown = useMemo(() => {
    const needle = q.trim().toLowerCase();
    return (data?.units ?? []).filter(
      (u) =>
        (showMissing || u.load !== 'not-found') &&
        (type === 'all' || u.type === type) &&
        matches(u, filter) &&
        (!needle || u.name.toLowerCase().includes(needle) || u.description.toLowerCase().includes(needle)),
    );
  }, [data, filter, type, q, showMissing]);

  if (error && !data) {
    return (
      <div className="page">
        <h1 className="page-title">Services</h1>
        <p className="banner" role="alert">
          {explain(error)}
        </p>
      </div>
    );
  }
  if (!data) return <p className="muted">Reading systemd units…</p>;

  const failed = data.units.filter((u) => u.active === 'failed');
  const running = data.units.filter((u) => u.active === 'active').length;
  const operate = data.operate?.available === true && csrf !== '';
  const configure = data.configure?.available === true && csrf !== '';
  const openDetail = (u: string) => {
    setLogUnit(null);
    setDetailUnit(u);
  };
  const protectedMap = data.protected ?? {};
  const protectedGroups = new Map<string, { reason: string; units: string[] }>();
  for (const [name, p] of Object.entries(protectedMap)) {
    const key = p.category ?? 'other';
    const g = protectedGroups.get(key) ?? { reason: p.reason ?? '', units: [] };
    g.units.push(name);
    protectedGroups.set(key, g);
  }
  function actionCell(u: Unit) {
    // Runtime actions need a loaded unit (M2-2, unchanged). A boot-time change
    // also applies to an installed unit systemd has not loaded yet ("not-loaded",
    // e.g. a disabled service that never ran): the broker loads it to review it.
    const installed = u.load === 'loaded' || u.load === 'not-loaded';
    if (u.type !== 'service' || !installed || !isOperableName(u.name)) return null;
    const p = protectedMap[u.name];
    if (p?.protected) {
      return (
        <span className="tag" aria-describedby="protected-units">
          Protected<span className="visually-hidden">: {p.reason}</span>
        </span>
      );
    }
    const boot = configure && isEnablementName(u.name) ? bootActionFor(u) : null;
    return (
      <span className="row-actions">
        {(operate && u.load === 'loaded' ? actionsFor(u) : []).map((a) => (
          <button
            key={a}
            type="button"
            className="ghost small"
            aria-label={`${actionLabel[a]} ${u.name}`}
            aria-haspopup="dialog"
            onClick={() => setOp({ unit: u.name, action: a })}
          >
            {actionLabel[a]}
          </button>
        ))}
        {boot && (
          <button
            type="button"
            className="ghost small"
            aria-label={`${boot === 'enable' ? 'Enable' : 'Disable'} at boot: ${u.name}`}
            aria-haspopup="dialog"
            onClick={() => setOp({ unit: u.name, action: boot })}
          >
            {boot === 'enable' ? 'Enable at boot' : 'Disable at boot'}
          </button>
        )}
      </span>
    );
  }
  return (
    <div className="page">
      <header className="page-head">
        <h1 className="page-title">Services</h1>
        <p className="page-sub">
          {data.units.length} units, {running} active, {failed.length} failed
          {data.systemd_version ? `. ${data.systemd_version}` : ''}.{' '}
          {operate
            ? 'You can start, stop and restart .service units that are not protected. Every operation is reviewed first, stop and restart ask for your sudo password, and the result shown is the state systemd reports afterwards.'
            : `Starting, stopping and restarting: ${data.operate?.reason ?? 'not available.'}`}{' '}
          {configure
            ? 'You can also enable or disable a service at boot. That is a separate, persistent setting: it does not start or stop the service now and systemd is not reloaded. systemd applies it at the next boot, or earlier if it reloads its configuration for another reason (package updates commonly do). It is reviewed first and always asks for your sudo password.'
            : `Enabling or disabling at boot: ${data.configure?.reason ?? 'not available.'}`}
        </p>
      </header>

      <LiveIndicator {...live} />
      {error && (
        <p className="banner" role="alert">
          {explain(error)} Showing the last successful reading.
        </p>
      )}
      {failed.length > 0 && (
        <section className="panel panel-alert" aria-labelledby="h-failed">
          <h2 id="h-failed">Failed units</h2>
          <ul className="failed-list">
            {failed.map((u) => (
              <li key={u.name}>
                <strong className="mono">{u.name}</strong> <span className="muted">{u.description}</span>
              </li>
            ))}
          </ul>
          <p className="footnote">
            Inspect with <code>systemctl status {failed[0]?.name}</code> and{' '}
            <code>journalctl -u {failed[0]?.name}</code>.
          </p>
        </section>
      )}

      <ViewTabs view={view} onChange={setView} />
      {view === 'timers' && (
        <section className="panel" role="tabpanel" id="panel-timers" aria-labelledby="tab-timers">
          <TimersView onUnauthorized={onUnauthorized} onDetail={openDetail} />
        </section>
      )}
      {view === 'sockets' && (
        <section className="panel" role="tabpanel" id="panel-sockets" aria-labelledby="tab-sockets">
          <SocketsView onUnauthorized={onUnauthorized} onDetail={openDetail} />
        </section>
      )}
      <section
        className="panel"
        role="tabpanel"
        id="panel-units"
        aria-labelledby="tab-units"
        hidden={view !== 'units'}
      >
        <div className="toolbar">
          <fieldset className="segmented">
            <legend className="visually-hidden">Filter by state</legend>
            {filters.map((f) => (
              <label key={f.id} className={filter === f.id ? 'on' : ''}>
                <input
                  type="radio"
                  name="state"
                  value={f.id}
                  checked={filter === f.id}
                  onChange={() => setFilter(f.id)}
                />
                {f.label}
              </label>
            ))}
          </fieldset>
          <label className="inline-field">
            Type
            <select value={type} onChange={(e) => setType(e.target.value)}>
              <option value="all">All types</option>
              {types.map((t) => (
                <option key={t} value={t}>
                  {t}
                </option>
              ))}
            </select>
          </label>
          <label className="inline-field grow">
            <span className="visually-hidden">Search units</span>
            <input
              type="search"
              placeholder="Search by name or description"
              value={q}
              onChange={(e) => setQ(e.target.value)}
            />
          </label>
        </div>
        <label className="inline-check">
          <input type="checkbox" checked={showMissing} onChange={(e) => setShowMissing(e.target.checked)} />
          Show units that aren’t installed (referenced but not found)
        </label>
        <p className="result-count" aria-live="polite">
          Showing {shown.length} of {data.units.length}
        </p>
        <DataTable
          caption="Units"
          rows={shown}
          rowKey={(u) => u.name}
          rowTone={(u) => (u.active === 'failed' ? 'crit' : undefined)}
          emptyState="No units match these filters."
          columns={[
            {
              id: 'name',
              label: 'Unit',
              rowHeader: true,
              sortValue: (u) => u.name,
              render: (u) => (
                <code data-unit={u.name} tabIndex={-1}>
                  {u.name}
                </code>
              ),
            },
            {
              id: 'state',
              label: 'State',
              sortValue: (u) => u.active,
              render: (u) => (
                <>
                  <StatusIndicator
                    tone={tone(u) === 'idle' ? 'unknown' : (tone(u) as 'ok' | 'warn' | 'crit')}
                    label={u.active}
                  />{' '}
                  <span className="muted">({u.sub})</span>
                  {u.load !== 'loaded' && <span className="tag">{u.load}</span>}
                </>
              ),
            },
            {
              id: 'boot',
              label: 'At boot',
              sortValue: (u) => u.unit_file_state ?? '',
              render: (u) => u.unit_file_state ?? '—',
            },
            {
              id: 'description',
              label: 'Description',
              sortValue: (u) => u.description,
              render: (u) => u.description,
            },
            ...(logsUsable
              ? [
                  {
                    id: 'logs',
                    label: 'Logs',
                    // services.unit.logs accepts only units list-units reports, so
                    // neither missing units nor installed-only files (not-loaded) get a button.
                    render: (u: Unit) =>
                      u.load !== 'not-found' &&
                      u.load !== 'not-loaded' && (
                        <button
                          type="button"
                          className="ghost small"
                          aria-label={`Show logs for ${u.name}`}
                          aria-pressed={logUnit === u.name}
                          onClick={() => {
                            setDetailUnit(null);
                            setLogUnit(u.name);
                          }}
                        >
                          Logs
                        </button>
                      ),
                  },
                ]
              : []),
            {
              id: 'detail',
              label: 'Details',
              render: (u: Unit) => (
                <button
                  type="button"
                  className="ghost small"
                  aria-label={`Show details of ${u.name}`}
                  aria-pressed={detailUnit === u.name}
                  onClick={() => openDetail(u.name)}
                >
                  Details
                </button>
              ),
            },
            ...(operate || configure
              ? [{ id: 'actions', label: 'Actions', render: (u: Unit) => actionCell(u) }]
              : []),
          ]}
        />
        {data.truncated && <p className="footnote">The list was truncated at 5,000 units.</p>}
        <details className="sources">
          <summary>Where this data comes from</summary>
          <p>
            <code>{data.source}</code>, via the privileged helper.
          </p>
        </details>
        {logs && !logsUsable && (
          <p className="footnote" role="note">
            Service logs: {logs.reason}
          </p>
        )}
        {(operate || configure) && protectedGroups.size > 0 && (
          <details className="sources" id="protected-units">
            <summary>Why some units can’t be started, stopped, restarted, enabled or disabled here</summary>
            <p>
              A fixed, built-in policy protects units whose interruption could lock you out, end sessions, or
              affect storage or the host itself. The privileged helper enforces it, including for aliases and
              dependencies. Manage these units on the host if you need to.
            </p>
            <ul>
              {[...protectedGroups.entries()].map(([cat, g]) => (
                <li key={cat}>
                  {g.reason}{' '}
                  <span className="muted">
                    ({g.units.slice(0, 8).join(', ')}
                    {g.units.length > 8 ? `, and ${g.units.length - 8} more` : ''})
                  </span>
                </li>
              ))}
            </ul>
          </details>
        )}
      </section>

      {op && (
        <ServiceActionDialog
          key={`${op.unit}/${op.action}`}
          unit={op.unit}
          action={op.action}
          csrf={csrf}
          stepUpUntil={stepUp}
          onStepUp={setStepUp}
          auditAvailable={auditAvailable}
          onUnauthorized={onUnauthorized}
          onShowLogs={logsUsable ? setLogUnit : undefined}
          returnFocus={() => focusUnit(op.unit)}
          onClose={(changed) => {
            setOp(null);
            if (changed) reload();
          }}
        />
      )}

      {detailUnit && (
        <UnitDetailPanel
          key={detailUnit}
          unit={detailUnit}
          csrf={csrf}
          canReadFile={filesUsable}
          fileReason={files?.reason}
          onClose={() => {
            const u = detailUnit;
            setDetailUnit(null);
            focusUnit(u);
          }}
          onUnauthorized={onUnauthorized}
        />
      )}

      {logsUsable && logUnit && (
        <UnitLogsPanel
          key={logUnit}
          unit={logUnit}
          csrf={csrf}
          onClose={() => setLogUnit(null)}
          onUnauthorized={onUnauthorized}
        />
      )}
    </div>
  );
}
