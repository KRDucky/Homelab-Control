// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';
import {
  ApiError,
  applyReplacement,
  planReplacement,
  reviewReplacement,
  stepUp,
  type ReplaceOutcome,
  type ReplacePlanReport,
  type ReplacePlanRequest,
  type ReplaceReview,
} from '../api';
import { formatBytes } from '../format';
import type { StorageNode } from '../storageModel';

const TECH: Record<ReplacePlanRequest['technology'], { label: string; target: string; member: string }> = {
  zfs: { label: 'ZFS pool', target: 'Pool name', member: 'Device as zpool status names it' },
  md: {
    label: 'Software RAID (mdadm)',
    target: 'Array device, e.g. /dev/md127',
    member: 'Member device, e.g. /dev/sdb1',
  },
  btrfs: { label: 'Btrfs', target: 'Filesystem UUID', member: 'Device path as btrfs reports it' },
};
const TECH_IDS = Object.keys(TECH) as ReplacePlanRequest['technology'][];

/**
 * M9: plan replacing a pool or array member with the selected disk. The server checks
 * the plan against zpool status, mdadm --detail or btrfs and lists the commands; it
 * runs nothing, and this panel has no button that does.
 */
export function ReplacePlan({
  disk,
  csrf,
  onUnauthorized,
  canRun = false,
}: {
  disk: StorageNode;
  csrf: string;
  onUnauthorized: () => void;
  /** The session has storage.replace (M9-2): offer to review and run the plan. */
  canRun?: boolean;
}) {
  const byID = (disk.identifiers ?? []).find((i) => i.kind === 'by-id')?.value;
  const [tech, setTech] = useState<ReplacePlanRequest['technology']>('zfs');
  const [target, setTarget] = useState('');
  const [member, setMember] = useState('');
  const [report, setReport] = useState<ReplacePlanReport | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const t = TECH[tech];

  if (!byID) {
    return (
      <p className="banner" role="status">
        This disk has no /dev/disk/by-id name, so it cannot be planned as a replacement.
      </p>
    );
  }
  const plan = async () => {
    setBusy(true);
    setError(null);
    try {
      setReport(
        await planReplacement(csrf, {
          technology: tech,
          target: target.trim(),
          member: member.trim(),
          new: byID,
        }),
      );
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) onUnauthorized();
      else setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <details className="replace-plan">
      <summary>Plan replacing a pool or array member with this disk</summary>
      <p>
        Read-only. The plan is checked against the storage tools and lists the commands to run; nothing is run
        from here. The replacement is <code>{byID}</code>.
      </p>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void plan();
        }}
      >
        <label>
          Technology{' '}
          <select value={tech} onChange={(e) => setTech(e.target.value as ReplacePlanRequest['technology'])}>
            {TECH_IDS.map((id) => (
              <option key={id} value={id}>
                {TECH[id].label}
              </option>
            ))}
          </select>
        </label>{' '}
        <label>
          {t.target} <input value={target} onChange={(e) => setTarget(e.target.value)} required />
        </label>{' '}
        <label>
          {t.member} <input value={member} onChange={(e) => setMember(e.target.value)} required />
        </label>{' '}
        <button type="submit" disabled={busy}>
          Check plan
        </button>
      </form>
      {error && (
        <p className="banner" role="alert">
          {error}
        </p>
      )}
      {report && <ReplaceReport report={report} />}
      {report?.ok && canRun && byID && (
        <RunReplacement
          key={JSON.stringify([tech, target, member, byID])}
          request={{ technology: tech, target: target.trim(), member: member.trim(), new: byID }}
          csrf={csrf}
          onUnauthorized={onUnauthorized}
        />
      )}
    </details>
  );
}

export function ReplaceReport({ report }: { report: ReplacePlanReport }) {
  return (
    <div>
      <p role="status">
        {report.ok
          ? 'The checks pass. Follow the steps in order.'
          : 'The plan is refused: fix the failed checks first.'}
      </p>
      <table aria-label="Replacement checks">
        <thead>
          <tr>
            <th scope="col">Check</th>
            <th scope="col">Result</th>
            <th scope="col">Detail</th>
          </tr>
        </thead>
        <tbody>
          {report.checks.map((c) => (
            <tr key={c.id}>
              <td>{c.id}</td>
              <td>{c.status}</td>
              <td>{c.detail}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {(report.old || report.new) && (
        <p>
          {report.old && (
            <>
              Old disk:{' '}
              <code>
                {report.old.confirm_with ??
                  report.old.serial ??
                  report.old.controller_serial ??
                  report.old.node}
              </code>
              {report.old.size_bytes ? ` (${formatBytes(report.old.size_bytes)})` : ''}.{' '}
            </>
          )}
          {report.new && (
            <>
              New disk:{' '}
              <code>
                {report.new.confirm_with ??
                  report.new.serial ??
                  report.new.controller_serial ??
                  report.new.node}
              </code>
              {report.new.size_bytes ? ` (${formatBytes(report.new.size_bytes)})` : ''}.
            </>
          )}
        </p>
      )}
      {report.ok && (
        <ol aria-label="Replacement steps">
          {report.steps.map((s, i) => (
            <li key={i}>
              {s.text}
              {s.destructive ? ' (overwrites the new disk)' : ''}
              {s.command && (
                <>
                  {' '}
                  <code>{s.command.join(' ')}</code>
                </>
              )}
            </li>
          ))}
        </ol>
      )}
      {report.notes.map((n) => (
        <p key={n} className="muted">
          {n}
        </p>
      ))}
    </div>
  );
}

/**
 * M9-2: review the plan with the helper, then run it after the new disk's label serial is typed and the
 * password is entered again. The helper checks everything again before it runs anything.
 */
export function RunReplacement({
  request,
  csrf,
  onUnauthorized,
  onOutcome,
}: {
  request: ReplacePlanRequest;
  csrf: string;
  onUnauthorized: () => void;
  /** Called with the outcome of an apply (the guided swap moves on when it succeeded). */
  onOutcome?: (outcome: ReplaceOutcome) => void;
}) {
  const [review, setReview] = useState<ReplaceReview | null>(null);
  const [serial, setSerial] = useState('');
  const [password, setPassword] = useState('');
  const [outcome, setOutcome] = useState<ReplaceOutcome | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const fail = (e: unknown) => {
    if (e instanceof ApiError && e.status === 401) onUnauthorized();
    else setError(e instanceof Error ? e.message : String(e));
  };
  const doReview = async () => {
    setBusy(true);
    setError(null);
    setOutcome(null);
    try {
      setReview(await reviewReplacement(csrf, request));
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };
  const run = async () => {
    if (!review?.token) return;
    setBusy(true);
    setError(null);
    try {
      if (review.step_up_required) await stepUp(password, csrf);
      const result = await applyReplacement(csrf, {
        ...request,
        token: review.token,
        confirm_serial: serial.trim(),
      });
      setOutcome(result);
      onOutcome?.(result);
      setReview(null);
      setPassword('');
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="replace-run">
      {!review && !outcome && (
        <button type="button" disabled={busy} onClick={() => void doReview()}>
          Review running this replacement
        </button>
      )}
      {review && (
        <div>
          {review.refused ? (
            <p className="banner" role="status">
              The helper will not run this plan: {review.refused}.
            </p>
          ) : (
            <form
              onSubmit={(e) => {
                e.preventDefault();
                void run();
              }}
            >
              <p>These commands will run, in order:</p>
              <ol aria-label="Commands to run">
                {review.commands.map((c, i) => (
                  <li key={i}>
                    <code>{c.join(' ')}</code>
                  </li>
                ))}
              </ol>
              <ul>
                {review.consequences.map((c) => (
                  <li key={c}>{c}</li>
                ))}
              </ul>
              <label>
                Type the serial printed on the new disk&apos;s label{' '}
                <input
                  value={serial}
                  onChange={(e) => setSerial(e.target.value)}
                  autoComplete="off"
                  required
                />
              </label>{' '}
              {review.step_up_required && (
                <label>
                  Your sudo password{' '}
                  <input
                    type="password"
                    value={password}
                    onChange={(e) => setPassword(e.target.value)}
                    autoComplete="current-password"
                    required
                  />
                </label>
              )}{' '}
              <button type="submit" disabled={busy || serial.trim() === ''}>
                Run replacement
              </button>
            </form>
          )}
        </div>
      )}
      {outcome && (
        <div role="status">
          <p>
            {outcome.outcome === 'succeeded'
              ? 'Started.'
              : outcome.outcome === 'failed'
                ? 'Not run.'
                : 'Uncertain.'}{' '}
            {outcome.message}
          </p>
          {outcome.steps.length > 0 && (
            <ol aria-label="Commands that ran">
              {outcome.steps.map((s, i) => (
                <li key={i}>
                  <code>{s.argv.join(' ')}</code> exited {s.exit_code}
                </li>
              ))}
            </ol>
          )}
          {(outcome.recovery ?? []).map((r) => (
            <p key={r} className="banner" role="alert">
              {r}
            </p>
          ))}
        </div>
      )}
      {error && (
        <p className="banner" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
