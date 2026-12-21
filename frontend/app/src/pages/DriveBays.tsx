// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useCallback, useEffect, useRef, useState, type ChangeEvent, type KeyboardEvent } from 'react';
import {
  ApiError,
  assignBay,
  createChassis,
  deleteChassis,
  getLayout,
  importLayout,
  unassignBay,
  updateChassis,
  type CellKind,
  type Chassis,
  type ChassisKind,
  type ChassisSpec,
  type DriveLayout,
} from '../api';
import {
  BAY_KINDS,
  BAY_STATE_TEXT,
  CELL_KINDS,
  bayState,
  hardwareLink,
  redactedLayout,
  slotText,
  unassignedDrives,
} from '../bayModel';
import { formatBytes } from '../format';
import {
  driveLabel,
  labelSerial,
  type DriveLabelPreference,
  type StorageHardware,
  type StorageNode,
} from '../storageModel';
import { Section } from '../ui';
import { explain, useData } from '../useData';

// Manual drive-bay layout (M2-5 Stage A). Locations are the administrator's
// statements, shown as "manual, unverified". Nothing here touches the host.

const CHASSIS_KINDS: ChassisKind[] = ['server', 'shelf', 'external', 'desktop'];
const MAX_IMPORT_BYTES = 8 * 1024 * 1024;
type Selected = { chassis: number; row: number; col: number };

function specOf(
  c: Chassis,
  change?: { row: number; col: number; kind: CellKind; label: string },
): ChassisSpec {
  return {
    name: c.name,
    kind: c.kind,
    rows: c.rows,
    cols: c.cols,
    cells: c.cells.map((cell) =>
      change && cell.row === change.row && cell.col === change.col
        ? change
        : { row: cell.row, col: cell.col, kind: cell.kind, label: cell.label },
    ),
  };
}

function bayName(c: Chassis, row: number, col: number) {
  const cell = c.cells.find((x) => x.row === row && x.col === col);
  return `${c.name} → Row ${row + 1} → Column ${col + 1}${cell?.label ? ` → ${cell.label}` : ''}`;
}

export function DriveBays({
  csrf,
  nodes,
  canManage,
  preference,
  onUnauthorized,
  hardware,
  onLayout,
}: {
  csrf: string;
  nodes: StorageNode[] | undefined;
  canManage: boolean;
  preference: DriveLabelPreference;
  onUnauthorized: () => void;
  /** Stage B: read-only enclosure evidence shown next to a present bay. */
  hardware?: StorageHardware | undefined;
  /** Stage B: the current layout, so other storage views can show location badges. */
  onLayout?: (layout: DriveLayout | undefined) => void;
}) {
  const { data, error, live } = useData(
    useCallback(() => getLayout(csrf), [csrf]),
    { onUnauthorized },
  );
  const [saved, setSaved] = useState<DriveLayout | null>(null);
  const [selected, setSelected] = useState<Selected | null>(null);
  const [focus, setFocus] = useState<Selected | null>(null);
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const [draft, setDraft] = useState<ChassisSpec>({ name: '', kind: 'server', rows: 2, cols: 4 });
  const [cellDraft, setCellDraft] = useState<{ kind: CellKind; label: string } | null>(null);
  const [drive, setDrive] = useState('');
  const [resize, setResize] = useState<{ id: number; name: string; rows: number; cols: number } | null>(null);
  const importRef = useRef<HTMLInputElement>(null);
  const layout = saved ?? data;
  useEffect(() => {
    onLayout?.(layout ?? undefined);
  }, [layout, onLayout]);

  async function run(action: () => Promise<DriveLayout>, done: string) {
    setBusy(true);
    setMessage('');
    try {
      setSaved(await action());
      setMessage(done);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) onUnauthorized();
      setMessage(
        err instanceof ApiError
          ? err.message
          : 'The server did not respond; nothing is known to have changed.',
      );
      // A conflict means the layout changed elsewhere: drop the stale snapshot
      // and re-sync to the server's current state instead of lingering stale.
      if (err instanceof ApiError && err.status === 409) {
        setSaved(null);
        live.onRetry();
      }
    } finally {
      setBusy(false);
    }
  }

  async function handleImport(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0];
    if (!file) return;
    setMessage('');
    if (file.size > MAX_IMPORT_BYTES) {
      setMessage('Import refused: the file exceeds the 8 MiB limit.');
      event.target.value = '';
      return;
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(await file.text());
    } catch {
      setMessage('Import refused: the file is not valid JSON.');
      event.target.value = '';
      return;
    }
    const chassis = (parsed as { chassis?: unknown } | null)?.chassis;
    if (!Array.isArray(chassis)) {
      setMessage('Import refused: the file has no chassis array.');
      event.target.value = '';
      return;
    }
    setBusy(true);
    try {
      setSaved(await importLayout(chassis, csrf));
      setMessage('Layout imported (geometry added; assignment identities discarded).');
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) onUnauthorized();
      setMessage(err instanceof ApiError ? err.message : 'Import failed.');
    } finally {
      setBusy(false);
      event.target.value = '';
    }
  }

  if (!layout) {
    return (
      <Section
        title="Drives & bays (manual layout)"
        id="drive-bays"
        meta={{ status: 'unavailable', sources: [] }}
      >
        <p role={error ? 'alert' : 'status'}>{error ? explain(error) : 'Reading drive-bay layout…'}</p>
      </Section>
    );
  }

  const free = unassignedDrives(nodes ?? [], layout.chassis);
  const chassis = selected ? layout.chassis.find((c) => c.id === selected.chassis) : undefined;
  const cell = chassis?.cells.find((x) => x.row === selected?.row && x.col === selected?.col);
  const current = cell ? bayState(cell, nodes) : undefined;

  function select(next: Selected) {
    setSelected(next);
    setFocus(next);
    setCellDraft(null);
    setDrive('');
  }

  function onGridKey(c: Chassis, event: KeyboardEvent<HTMLDivElement>) {
    const at = focus?.chassis === c.id ? focus : { chassis: c.id, row: 0, col: 0 };
    const moves: Record<string, [number, number]> = {
      ArrowUp: [-1, 0],
      ArrowDown: [1, 0],
      ArrowLeft: [0, -1],
      ArrowRight: [0, 1],
    };
    const move = moves[event.key];
    if (!move) return;
    event.preventDefault();
    const next = {
      chassis: c.id,
      row: Math.min(c.rows - 1, Math.max(0, at.row + move[0])),
      col: Math.min(c.cols - 1, Math.max(0, at.col + move[1])),
    };
    select(next);
    event.currentTarget.querySelector<HTMLButtonElement>(`[data-bay="${next.row}-${next.col}"]`)?.focus();
  }

  return (
    <Section
      title="Drives & bays (manual layout)"
      id="drive-bays"
      live={live}
      meta={{
        status: nodes ? 'ok' : 'partial',
        sources: ['state.db (administrator-entered layout)'],
        notes: nodes ? [] : ['No current storage observation; bay presence is unknown.'],
      }}
    >
      <p className="banner">
        Bay locations are entered by an administrator and are <strong>manual, unverified</strong>. They are
        not read from enclosure or controller hardware. Drives are matched by persistent identity only, never
        by a kernel name such as /dev/sdX.
      </p>
      <p role="status" aria-live="polite">
        {message}
      </p>
      <div className="toolbar">
        <button
          type="button"
          className="ghost"
          onClick={() => {
            const blob = new Blob([JSON.stringify(redactedLayout(layout), null, 2)], {
              type: 'application/json',
            });
            const url = URL.createObjectURL(blob);
            const a = document.createElement('a');
            a.href = url;
            a.download = 'homelab-control-layout-redacted.json';
            a.click();
            URL.revokeObjectURL(url);
          }}
        >
          Export layout (identifiers redacted)
        </button>
        <input
          ref={importRef}
          type="file"
          accept="application/json,.json"
          style={{ display: 'none' }}
          onChange={handleImport}
        />
        <button
          type="button"
          className="ghost"
          disabled={!canManage || busy}
          onClick={() => importRef.current?.click()}
        >
          Import layout
        </button>
        <span className="muted">
          Import adds unassigned geometry only; assignment identities are discarded.
        </span>
        <span className="muted">
          Export keeps names and labels as written and omits drive identities and assignment metadata.
        </span>
      </div>
      {layout.chassis.length === 0 && <p className="muted">No chassis has been described yet.</p>}
      {layout.chassis.map((c) => (
        <div key={c.id}>
          <h3 className="subhead">
            {c.name}{' '}
            <span className="muted">
              ({c.kind}, {c.rows} × {c.cols})
            </span>
          </h3>
          <div role="grid" aria-label={`${c.name} bays`} onKeyDown={(event) => onGridKey(c, event)}>
            {Array.from({ length: c.rows }, (_, row) => (
              <div role="row" key={row} className="toolbar">
                {Array.from({ length: c.cols }, (_, col) => {
                  const x = c.cells.find((cc) => cc.row === row && cc.col === col);
                  if (!x) return null;
                  const st = bayState(x, nodes).state;
                  const at = focus?.chassis === c.id ? focus : { row: 0, col: 0 };
                  const isFocus = at.row === row && at.col === col;
                  const isSelected =
                    selected?.chassis === c.id && selected.row === row && selected.col === col;
                  return (
                    <div role="gridcell" key={col} aria-selected={isSelected}>
                      <button
                        type="button"
                        className={isSelected ? undefined : 'ghost'}
                        data-bay={`${row}-${col}`}
                        tabIndex={isFocus ? 0 : -1}
                        onClick={() => select({ chassis: c.id, row, col })}
                        onDragOver={(e) => {
                          if (canManage && !x.assignment && BAY_KINDS.has(x.kind)) e.preventDefault();
                        }}
                        onDrop={(e) => {
                          e.preventDefault();
                          if (busy || !(canManage && !x.assignment && BAY_KINDS.has(x.kind))) return;
                          const id = e.dataTransfer.getData('application/x-hc-drive');
                          if (!id) return;
                          select({ chassis: c.id, row, col });
                          run(
                            () => assignBay(c.id, row, col, id, c.version, csrf),
                            'Drive assigned (manual, unverified).',
                          );
                        }}
                        aria-label={`${bayName(c, row, col)}: ${BAY_STATE_TEXT[st]}`}
                      >
                        {x.label || `R${row + 1}C${col + 1}`}
                        <span className="muted"> {x.kind}</span>
                        <span className="tag">{BAY_STATE_TEXT[st]}</span>
                      </button>
                    </div>
                  );
                })}
              </div>
            ))}
          </div>
          {canManage && (
            <div className="toolbar">
              {resize?.id === c.id ? (
                <>
                  <label className="inline-field">
                    Name
                    <input
                      maxLength={64}
                      value={resize.name}
                      onChange={(e) => setResize({ ...resize, name: e.target.value })}
                    />
                  </label>
                  <label className="inline-field">
                    Rows
                    <input
                      type="number"
                      min={1}
                      max={24}
                      value={resize.rows}
                      onChange={(e) => setResize({ ...resize, rows: Number(e.target.value) })}
                    />
                  </label>
                  <label className="inline-field">
                    Columns
                    <input
                      type="number"
                      min={1}
                      max={24}
                      value={resize.cols}
                      onChange={(e) => setResize({ ...resize, cols: Number(e.target.value) })}
                    />
                  </label>
                  <button
                    type="button"
                    disabled={busy}
                    onClick={() => {
                      const spec = specOf(c);
                      spec.name = resize.name;
                      spec.rows = resize.rows;
                      spec.cols = resize.cols;
                      spec.cells = (spec.cells ?? []).filter(
                        (x) => x.row < resize.rows && x.col < resize.cols,
                      );
                      setResize(null);
                      setSelected(null);
                      run(() => updateChassis(c.id, spec, c.version, csrf), `Saved ${resize.name}.`);
                    }}
                  >
                    Save chassis
                  </button>
                </>
              ) : (
                <button
                  type="button"
                  className="ghost"
                  onClick={() => setResize({ id: c.id, name: c.name, rows: c.rows, cols: c.cols })}
                >
                  Edit chassis {c.name}
                </button>
              )}
              <button
                type="button"
                className="ghost"
                disabled={busy}
                onClick={() => run(() => deleteChassis(c.id, c.version, csrf), `Deleted ${c.name}.`)}
              >
                Delete chassis {c.name}
              </button>
            </div>
          )}
        </div>
      ))}

      {chassis && cell && current && selected && (
        <div aria-label="Selected bay">
          <h3 className="subhead">{bayName(chassis, selected.row, selected.col)}</h3>
          <dl className="facts">
            <div>
              <dt>Bay state</dt>
              <dd>{BAY_STATE_TEXT[current.state]}</dd>
            </div>
            <div>
              <dt>Location confidence</dt>
              <dd>
                {cell.assignment
                  ? `Manual, unverified — stated by ${cell.assignment.assigned_by} on ${new Date(cell.assignment.assigned_at).toLocaleString()}`
                  : 'No assignment'}
              </dd>
            </div>
            {cell.assignment && (
              <>
                <div>
                  <dt>Assigned drive (label serial)</dt>
                  <dd className="mono">
                    {cell.assignment.serial ||
                      (current.state === 'present' && current.node
                        ? labelSerial(current.node)
                        : 'Not recorded (assigned before serials were kept)')}
                  </dd>
                </div>
                <div>
                  <dt>Matched by (persistent identity)</dt>
                  <dd className="mono">{cell.assignment.identity}</dd>
                </div>
              </>
            )}
            {current.node && (
              <>
                <div>
                  <dt>Drive</dt>
                  <dd className="mono">{driveLabel(current.node, preference).value}</dd>
                </div>
                <div>
                  <dt>Kernel name (volatile, not an identity)</dt>
                  <dd className="mono">{current.node.name}</dd>
                </div>
                <div>
                  <dt>Observed size</dt>
                  <dd>
                    {current.node.size_bytes === undefined
                      ? 'Not reported'
                      : formatBytes(current.node.size_bytes)}
                  </dd>
                </div>
                <div>
                  <dt>Identity status</dt>
                  <dd>{current.node.identity_status}</dd>
                </div>
                {current.state === 'present' && (
                  <div>
                    <dt>Enclosure slot (hardware evidence, not a verified bay)</dt>
                    <dd>
                      {slotText(hardwareLink(hardware, current.node.id) ?? {}) ??
                        'No enclosure slot reported for this drive'}
                    </dd>
                  </div>
                )}
                <div>
                  <dt>Identifiers</dt>
                  <dd>
                    <ul>
                      {(current.node.identifiers ?? []).map((id) => (
                        <li key={`${id.kind}:${id.value}`} className="mono">
                          {id.kind}: {id.value}
                          {id.ambiguous ? ' (duplicated, ambiguous)' : ''}
                        </li>
                      ))}
                    </ul>
                  </dd>
                </div>
              </>
            )}
          </dl>
          {current.state === 'missing' && (
            <p>
              The assigned drive is not in the current inventory. Its assignment is kept. A replacement drive
              is never assigned automatically: unassign this bay, then assign the new drive.
            </p>
          )}
          {current.state === 'mismatch' && (
            <p>
              The assigned identity is duplicated or no longer belongs to exactly one whole disk. Verify the
              drive physically before relying on this location.
            </p>
          )}
          {canManage && (
            <div className="toolbar">
              <label className="inline-field">
                Cell type
                <select
                  value={cellDraft?.kind ?? cell.kind}
                  onChange={(e) =>
                    setCellDraft({ kind: e.target.value as CellKind, label: cellDraft?.label ?? cell.label })
                  }
                >
                  {CELL_KINDS.map((k) => (
                    <option key={k} value={k}>
                      {k}
                    </option>
                  ))}
                </select>
              </label>
              <label className="inline-field">
                Label
                <input
                  value={cellDraft?.label ?? cell.label}
                  maxLength={64}
                  onChange={(e) =>
                    setCellDraft({ kind: cellDraft?.kind ?? cell.kind, label: e.target.value })
                  }
                />
              </label>
              <button
                type="button"
                disabled={busy || !cellDraft}
                onClick={() =>
                  cellDraft &&
                  run(
                    () =>
                      updateChassis(
                        chassis.id,
                        specOf(chassis, { row: cell.row, col: cell.col, ...cellDraft }),
                        chassis.version,
                        csrf,
                      ),
                    'Bay saved.',
                  )
                }
              >
                Save bay
              </button>
              {cell.assignment ? (
                <button
                  type="button"
                  disabled={busy}
                  onClick={() =>
                    run(
                      () => unassignBay(chassis.id, cell.row, cell.col, chassis.version, csrf),
                      'Assignment removed.',
                    )
                  }
                >
                  Unassign drive
                </button>
              ) : (
                BAY_KINDS.has(cell.kind) && (
                  <>
                    <label className="inline-field">
                      Drive to assign
                      <select value={drive} onChange={(e) => setDrive(e.target.value)}>
                        <option value="">Choose a drive…</option>
                        {free.eligible.map((node) => {
                          const label = driveLabel(node, preference);
                          return (
                            <option key={node.persistent_id} value={node.persistent_id}>
                              {label.value} ({label.kind}
                              {node.size_bytes === undefined ? '' : `, ${formatBytes(node.size_bytes)}`})
                            </option>
                          );
                        })}
                      </select>
                    </label>
                    <button
                      type="button"
                      disabled={busy || !drive}
                      onClick={() =>
                        run(
                          () => assignBay(chassis.id, cell.row, cell.col, drive, chassis.version, csrf),
                          'Drive assigned (manual, unverified).',
                        )
                      }
                    >
                      Assign drive
                    </button>
                  </>
                )
              )}
            </div>
          )}
        </div>
      )}

      <h3 className="subhead">Drives not assigned to a bay</h3>
      {!nodes ? (
        <p>No current storage observation.</p>
      ) : (
        <ul aria-label="Unassigned drives">
          {free.eligible.map((node) => (
            <li
              key={node.id}
              className="mono"
              draggable={canManage}
              onDragStart={(e) => {
                e.dataTransfer.setData('application/x-hc-drive', node.persistent_id ?? '');
                e.dataTransfer.effectAllowed = 'move';
              }}
            >
              {driveLabel(node, preference).value}
            </li>
          ))}
          {free.ineligible.map((node) => (
            <li key={node.id}>
              <span className="mono">{driveLabel(node, preference).value}</span> — cannot be assigned: no
              unique WWN, NVMe UUID or serial identity observed
            </li>
          ))}
          {free.eligible.length + free.ineligible.length === 0 && <li>None observed.</li>}
        </ul>
      )}

      {canManage && (
        <form
          aria-label="Add chassis"
          onSubmit={(e) => {
            e.preventDefault();
            run(() => createChassis(draft, csrf), `Added ${draft.name}.`);
          }}
        >
          <h3 className="subhead">Add chassis</h3>
          <div className="toolbar">
            <label className="inline-field">
              Name
              <input
                required
                maxLength={64}
                value={draft.name}
                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              />
            </label>
            <label className="inline-field">
              Type
              <select
                value={draft.kind}
                onChange={(e) => setDraft({ ...draft, kind: e.target.value as ChassisKind })}
              >
                {CHASSIS_KINDS.map((k) => (
                  <option key={k} value={k}>
                    {k}
                  </option>
                ))}
              </select>
            </label>
            <label className="inline-field">
              Rows
              <input
                type="number"
                min={1}
                max={24}
                value={draft.rows}
                onChange={(e) => setDraft({ ...draft, rows: Number(e.target.value) })}
              />
            </label>
            <label className="inline-field">
              Columns
              <input
                type="number"
                min={1}
                max={24}
                value={draft.cols}
                onChange={(e) => setDraft({ ...draft, cols: Number(e.target.value) })}
              />
            </label>
            <button type="submit" disabled={busy}>
              Add chassis
            </button>
          </div>
        </form>
      )}
    </Section>
  );
}
