// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useRef, useState } from 'react';
import { ApiError, dryRunPartitionPlan, type PartitionPlanReport } from '../api';
import { formatBytes } from '../format';
import type { StorageEdge, StorageNode } from '../storageModel';
import { PartitionWrite } from './StorageWrite';

const FILESYSTEMS = ['none', 'ext4', 'xfs', 'f2fs', 'btrfs', 'exfat', 'swap'] as const;

interface Row {
  start: string;
  size: string;
  fs: (typeof FILESYSTEMS)[number];
}

const emptyRow = (): Row => ({ start: '', size: '', fs: 'none' });

function allowedFilesystem(value: string | undefined): (typeof FILESYSTEMS)[number] | 'unknown' {
  const name = (value ?? '').trim().toLowerCase();
  if (name === '') return 'unknown';
  return FILESYSTEMS.find((item) => item === name) ?? 'unknown';
}

function formFilesystem(value: string): (typeof FILESYSTEMS)[number] {
  return FILESYSTEMS.find((item) => item === value) ?? 'none';
}

function wholeBytes(value: string): number | null {
  const text = value.trim();
  if (!/^[0-9]+$/.test(text)) return null;
  const n = Number(text);
  return Number.isSafeInteger(n) ? n : null;
}

type Slice = { start_bytes: number; size_bytes: number; filesystem: string };

type PartitionPlanProps = {
  disk: StorageNode;
  nodes: Map<string, StorageNode>;
  edges: StorageEdge[];
  csrf: string;
  onUnauthorized: () => void;
  /** The session has storage.partition: offer to write a layout that passed the dry run. */
  canPartition?: boolean;
  /** Called after a write returned an outcome. */
  onWritten?: (() => Promise<boolean> | undefined) | undefined;
};

export function PartitionPlan(props: PartitionPlanProps) {
  return <PartitionPlanForDisk key={`${props.disk.id}:${props.disk.size_bytes}`} {...props} />;
}

function PartitionPlanForDisk({
  disk,
  nodes,
  edges,
  csrf,
  onUnauthorized,
  canPartition = false,
  onWritten,
}: PartitionPlanProps) {
  const [rows, setRows] = useState<Row[]>([emptyRow(), emptyRow(), emptyRow(), emptyRow()]);
  const [report, setReport] = useState<PartitionPlanReport | null>(null);
  const [checked, setChecked] = useState<Slice[] | null>(null);
  const [message, setMessage] = useState('');
  const [busy, setBusy] = useState(false);
  const requestVersion = useRef(0);
  const resultKind = useRef<'observed' | 'proposal' | null>(null);

  function invalidateResult() {
    // Observed-layout validation does not depend on proposal inputs.
    if (resultKind.current !== 'proposal') return;
    requestVersion.current += 1;
    setBusy(false);
    setReport(null);
    setChecked(null);
    setMessage('');
  }

  const observed = edges
    .filter((edge) => edge.from === disk.id && edge.kind === 'contains')
    .map((edge) => nodes.get(edge.to))
    .filter((node): node is StorageNode => node !== undefined);
  const diskBytes = disk.size_bytes;
  const geometry =
    typeof diskBytes === 'number' &&
    Number.isSafeInteger(diskBytes) &&
    diskBytes > 0 &&
    observed.length > 0 &&
    observed.every(
      (node) =>
        typeof node.start_bytes === 'number' &&
        Number.isSafeInteger(node.start_bytes) &&
        node.start_bytes >= 0 &&
        typeof node.size_bytes === 'number' &&
        Number.isSafeInteger(node.size_bytes) &&
        node.size_bytes > 0,
    );

  async function run(parts: Slice[], kind: 'observed' | 'proposal') {
    if (typeof diskBytes !== 'number' || diskBytes <= 0) {
      setMessage('This disk has no observed size, so the layout cannot be checked.');
      return;
    }
    const version = ++requestVersion.current;
    resultKind.current = kind;
    setBusy(true);
    setMessage('');
    setReport(null);
    try {
      const next = await dryRunPartitionPlan(csrf, { disk_bytes: diskBytes, parts });
      if (version === requestVersion.current) {
        setReport(next);
        setChecked(kind === 'proposal' ? parts : null);
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) onUnauthorized();
      if (version === requestVersion.current) {
        setMessage(err instanceof ApiError ? err.message : 'Dry run failed.');
      }
    } finally {
      if (version === requestVersion.current) setBusy(false);
    }
  }

  function checkForm() {
    requestVersion.current += 1;
    resultKind.current = 'proposal';
    setBusy(false);
    const parts: Slice[] = [];
    for (const row of rows) {
      if (row.start.trim() === '' && row.size.trim() === '') continue;
      const start = wholeBytes(row.start);
      const size = wholeBytes(row.size);
      if (start === null || size === null) {
        setReport(null);
        setMessage('Start and size must be whole numbers of bytes.');
        return;
      }
      parts.push({ start_bytes: start, size_bytes: size, filesystem: row.fs });
    }
    if (parts.length === 0) {
      setReport(null);
      setMessage('Enter a start and size for at least one slice.');
      return;
    }
    void run(parts, 'proposal');
  }

  const barLabel = geometry
    ? `Partition layout: ${observed
        .map((node) => `${node.name} from ${node.start_bytes} bytes, ${node.size_bytes} bytes`)
        .join('; ')}`
    : '';

  return (
    <div className="partition-plan">
      <h3 className="subhead">Partition layout</h3>
      <p className="banner">
        {canPartition
          ? 'The dry run changes nothing. Writing a layout that passed it is a separate, reviewed step.'
          : 'Dry run only. Nothing is partitioned or formatted.'}
      </p>
      {observed.length === 0 && <p>No partitions observed on this disk.</p>}
      {observed.length > 0 && (
        <ul aria-label="Observed partitions">
          {observed.map((node) => (
            <li key={node.id}>
              <span className="mono">{node.name}</span>
              {typeof node.start_bytes === 'number'
                ? ` starts at ${formatBytes(node.start_bytes)}`
                : ' start not observed'}
              {typeof node.size_bytes === 'number'
                ? `, ${formatBytes(node.size_bytes)}`
                : ', size not observed'}
            </li>
          ))}
        </ul>
      )}
      {geometry && typeof diskBytes === 'number' && (
        <svg
          className="partition-bar"
          viewBox="0 0 1000 28"
          preserveAspectRatio="none"
          role="img"
          aria-label={barLabel}
        >
          {observed.map((node) => {
            const start = node.start_bytes;
            const size = node.size_bytes;
            if (start === undefined || size === undefined) return null;
            const x = Math.min(1000, (start / diskBytes) * 1000);
            const width = Math.max(0, Math.min(1000 - x, (size / diskBytes) * 1000));
            return (
              <rect
                key={node.id}
                className={width > 0 && width < 2 ? 'partition-tiny' : undefined}
                x={x}
                y="0"
                width={width}
                height="28"
              >
                <title>
                  {node.name} {formatBytes(size)}
                </title>
              </rect>
            );
          })}
        </svg>
      )}
      <p>
        <button
          type="button"
          disabled={!geometry || busy}
          onClick={() =>
            void run(
              observed.map((node) => ({
                start_bytes: node.start_bytes ?? 0,
                size_bytes: node.size_bytes ?? 0,
                filesystem: allowedFilesystem(node.filesystem_type),
              })),
              'observed',
            )
          }
        >
          Validate observed layout
        </button>
      </p>
      <form
        onSubmit={(event) => {
          event.preventDefault();
          checkForm();
        }}
      >
        <p className="muted">
          Check a proposal against the observed disk size
          {typeof diskBytes === 'number' ? ` (${formatBytes(diskBytes)})` : ''}. Empty rows are skipped.
        </p>
        <div className="partition-rows">
          {rows.map((row, index) => (
            <div className="partition-row" key={index}>
              <label>
                Slice {index + 1} start (bytes)
                <input
                  value={row.start}
                  inputMode="numeric"
                  onChange={(event) => {
                    invalidateResult();
                    setRows((current) =>
                      current.map((item, i) => (i === index ? { ...item, start: event.target.value } : item)),
                    );
                  }}
                />
              </label>
              <label>
                Slice {index + 1} size (bytes)
                <input
                  value={row.size}
                  inputMode="numeric"
                  onChange={(event) => {
                    invalidateResult();
                    setRows((current) =>
                      current.map((item, i) => (i === index ? { ...item, size: event.target.value } : item)),
                    );
                  }}
                />
              </label>
              <label>
                Slice {index + 1} filesystem
                <select
                  value={row.fs}
                  onChange={(event) => {
                    invalidateResult();
                    setRows((current) =>
                      current.map((item, i) =>
                        i === index ? { ...item, fs: formFilesystem(event.target.value) } : item,
                      ),
                    );
                  }}
                >
                  {FILESYSTEMS.map((name) => (
                    <option key={name} value={name}>
                      {name}
                    </option>
                  ))}
                </select>
              </label>
            </div>
          ))}
        </div>
        <button type="submit" disabled={busy || typeof diskBytes !== 'number' || diskBytes <= 0}>
          {busy ? 'Checking…' : 'Check dry run'}
        </button>
      </form>
      {message && (
        <p className="form-error" role="alert">
          {message}
        </p>
      )}
      {report && (
        <div>
          <p role="status">{report.ok ? 'Layout passed the dry run.' : 'Layout was rejected.'}</p>
          {report.errors.length > 0 && (
            <ul aria-label="Dry run errors">
              {report.errors.map((error) => (
                <li key={error}>{error}</li>
              ))}
            </ul>
          )}
          <ul aria-label="Dry run steps">
            {report.steps.map((step) => (
              <li key={`${step.action}:${step.detail}`}>{step.detail}</li>
            ))}
          </ul>
          {report.ok && canPartition && checked && (
            <PartitionWrite
              disk={disk}
              parts={checked}
              csrf={csrf}
              onUnauthorized={onUnauthorized}
              onWritten={onWritten}
            />
          )}
        </div>
      )}
    </div>
  );
}
