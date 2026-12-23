// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState } from 'react';
import {
  ApiError,
  applyExt4Format,
  applyPartitionWrite,
  planExt4Format,
  planPartitionWrite,
  stepUp,
  type StorageWriteOutcome,
  type StorageWritePlan,
} from '../api';
import type { StorageEdge, StorageNode } from '../storageModel';
import {
  checkedOutcome,
  containingDisk,
  looksFormattable,
  observedSerial,
  setUncertainWrite,
  uncertainWrite,
  writeTarget,
} from '../storageWrite';
import { explain } from '../useData';

type Common = {
  csrf: string;
  onUnauthorized: () => void;
  /**
   * Called after a write that may have changed the disk; the page probes again. A promise
   * says whether the new probe arrived (true) or failed (false).
   */
  onWritten?: (() => Promise<boolean> | undefined) | undefined;
};

type Refresh = 'pending' | 'done' | 'failed' | 'unknown';

/**
 * S2: review a storage write with the helper, then run it after the disk's label serial
 * is typed and the sudo password is entered. hc-storage-apply checks the disk again
 * before it writes anything.
 */
function WriteReview({
  gate,
  reviewLabel,
  runLabel,
  serial,
  review,
  apply,
  csrf,
  onUnauthorized,
  onWritten,
}: Common & {
  /** The disk the write goes to: an uncertain result blocks new reviews of it. */
  gate: string;
  reviewLabel: string;
  runLabel: string;
  /** What the person types to confirm: the serial on the disk label. */
  serial: string;
  review: () => Promise<StorageWritePlan>;
  apply: (token: string) => Promise<StorageWriteOutcome>;
}) {
  const [plan, setPlan] = useState<StorageWritePlan | null>(null);
  const [typed, setTyped] = useState('');
  const [password, setPassword] = useState('');
  const [outcome, setOutcome] = useState<StorageWriteOutcome | null>(null);
  const [error, setError] = useState<string | null>(null);
  // The write may have run but its result is not known (an uncertain outcome, or
  // no usable answer). No new review of this disk until the person has checked it.
  // Both write forms are keyed by their target, so another disk mounts a new form
  // that reads its own gate.
  const [unknown, setUnknownState] = useState<string | null>(() => uncertainWrite(gate));
  const [refresh, setRefresh] = useState<Refresh>('unknown');
  const [busy, setBusy] = useState(false);
  const setUnknown = (m: string | null) => {
    setUncertainWrite(gate, m);
    setUnknownState(m);
  };
  const written = () => {
    const p = onWritten?.();
    if (!p) {
      setRefresh('unknown');
      return;
    }
    setRefresh('pending');
    p.then(
      (ok) => setRefresh(ok ? 'done' : 'failed'),
      () => setRefresh('failed'),
    );
  };

  const fail = (e: unknown) => {
    if (e instanceof ApiError && e.status === 401) onUnauthorized();
    // The server's message is the refusal reason here (wrong sudo password, mounted,
    // a storage label); the page-level wording of explain() would hide it.
    else if (e instanceof ApiError) setError(e.message);
    else setError(explain(e instanceof Error ? e : new Error(String(e))));
  };
  const clearConfirm = () => {
    setTyped('');
    setPassword('');
  };
  const doReview = async () => {
    setBusy(true);
    setError(null);
    setOutcome(null);
    clearConfirm();
    try {
      setPlan(await review());
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };
  const run = async () => {
    if (!plan) return;
    setBusy(true);
    setError(null);
    let sent = false;
    try {
      if (plan.step_up_required) await stepUp(password, csrf);
      sent = true;
      const got = checkedOutcome(await apply(plan.token));
      if (!got) {
        setUnknown(
          'The write was sent, but its answer was empty or incomplete, so the write may or may not have run.',
        );
      } else if (got.outcome === 'uncertain') {
        setUnknown(got.message);
        setOutcome(got);
      } else setOutcome(got);
      written();
    } catch (e) {
      // A refusal the server answered (4xx other than a lost outcome) means
      // nothing ran. Anything else after the apply request left may have run.
      const answered = e instanceof ApiError && e.status < 500 && e.code !== 'outcome_unknown';
      if (sent && !answered && !(e instanceof ApiError && e.status === 401)) {
        setUnknown(
          e instanceof ApiError && e.code === 'outcome_unknown'
            ? e.message
            : 'The request to write was sent, but no answer came back, so the write may or may not have run.',
        );
        written();
      } else fail(e);
    } finally {
      // The token is single-use: any attempt needs a fresh review.
      setPlan(null);
      clearConfirm();
      setBusy(false);
    }
  };

  return (
    <div className="storage-write">
      {unknown && (
        <div role="alert" className="banner">
          <p>
            <strong>Uncertain.</strong> {unknown}{' '}
            {refresh === 'pending'
              ? 'The storage view is being read again.'
              : refresh === 'done'
                ? 'The storage view has been read again.'
                : refresh === 'failed'
                  ? 'Reading the storage view again failed; probe it again.'
                  : 'Read the storage view again.'}{' '}
            Check the disk there before you review anything on it again.
          </p>
          <button
            type="button"
            onClick={() => {
              setUnknown(null);
              setOutcome(null);
            }}
          >
            I have checked the disk
          </button>
        </div>
      )}
      {!plan && !unknown && outcome?.outcome !== 'succeeded' && (
        <p>
          <button type="button" disabled={busy} onClick={() => void doReview()}>
            {reviewLabel}
          </button>
        </p>
      )}
      {plan && (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            void run();
          }}
        >
          <p className="preview-bar">Preview · nothing has been changed yet</p>
          <p>{plan.effect}</p>
          <ul>
            {plan.consequences.map((c) => (
              <li key={c}>{c}</li>
            ))}
          </ul>
          {(plan.warnings ?? []).map((w) => (
            <p key={w} className="banner" role="status">
              {w}
            </p>
          ))}
          <label>
            Type the serial printed on the disk&apos;s label (<span className="mono">{serial}</span>){' '}
            <input value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" required />
          </label>{' '}
          {plan.step_up_required && (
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
          <button type="submit" disabled={busy || typed.trim() !== serial}>
            {runLabel}
          </button>{' '}
          <button
            type="button"
            className="ghost"
            disabled={busy}
            onClick={() => {
              setPlan(null);
              clearConfirm();
            }}
          >
            Cancel
          </button>
        </form>
      )}
      {outcome && (
        <div role="status">
          {outcome.outcome !== 'uncertain' && (
            <p>
              {outcome.outcome === 'succeeded' ? 'Done.' : 'Not done.'} {outcome.message}
            </p>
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

const NO_SERIAL =
  'The disk reports no serial of its own, or one it shares with another disk, so there is nothing on its label to confirm against.';

/** Write a GPT that passed the dry run to a whole disk. storage.partition. */
export function PartitionWrite({
  disk,
  parts,
  ...common
}: Common & {
  disk: StorageNode;
  parts: { start_bytes: number; size_bytes: number; filesystem: string }[];
}) {
  const target = writeTarget(disk, disk);
  const serial = observedSerial(disk);
  if ('refused' in target || !serial) {
    return (
      <p className="banner" role="status">
        The partition table cannot be written from here. {'refused' in target ? target.refused : NO_SERIAL}
      </p>
    );
  }
  const body = { ...target, disk_bytes: disk.size_bytes ?? 0, parts };
  return (
    <WriteReview
      gate={disk.id}
      key={JSON.stringify(body)}
      reviewLabel="Review writing this partition table"
      runLabel="Write partition table"
      serial={serial}
      review={() => planPartitionWrite(common.csrf, body)}
      apply={(token) => applyPartitionWrite(common.csrf, { ...body, token })}
      {...common}
    />
  );
}

/** Format a whole disk or a partition as ext4. ext4.format. */
export function Ext4Format({
  node,
  nodes,
  edges,
  ...common
}: Common & {
  node: StorageNode;
  nodes: Map<string, StorageNode>;
  edges: StorageEdge[];
}) {
  const disk = containingDisk(node, nodes, edges);
  const busy = looksFormattable(node, edges);
  const target = writeTarget(node, disk);
  const serial = disk ? observedSerial(disk) : undefined;
  return (
    <div className="ext4-format">
      <h3 className="subhead">Format as ext4</h3>
      {busy ? (
        <p className="muted">Not offered: {busy}</p>
      ) : 'refused' in target ? (
        <p className="banner" role="status">
          This cannot be formatted from here. {target.refused}
        </p>
      ) : !serial ? (
        <p className="banner" role="status">
          This cannot be formatted from here. {NO_SERIAL}
        </p>
      ) : (
        <>
          {node.filesystem_type && (
            <p className="banner" role="status">
              It carries a {node.filesystem_type} signature. Formatting erases it and everything stored in it.
            </p>
          )}
          <WriteReview
            gate={disk?.id ?? node.id}
            key={JSON.stringify(target)}
            reviewLabel="Review formatting as ext4"
            runLabel="Format as ext4"
            serial={serial}
            review={() => planExt4Format(common.csrf, target)}
            apply={(token) => applyExt4Format(common.csrf, { ...target, token })}
            {...common}
          />
        </>
      )}
    </div>
  );
}
