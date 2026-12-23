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
import { confirmSerial, containingDisk, looksFormattable, writeTarget } from '../storageWrite';
import { explain } from '../useData';

/** Why an erasing write is withheld: there is no single label serial to type. */
const NO_SERIAL =
  'The disk does not report exactly one serial of its own (an NVMe controller serial does not count), so there is no label serial to confirm the write with.';

type Common = {
  csrf: string;
  onUnauthorized: () => void;
  /** Called after the helper answered with an outcome; the page probes again. */
  onWritten?: (() => void) | undefined;
};

/**
 * S2: review a storage write with the helper, then run it after the disk's label serial
 * is typed and the sudo password is entered. hc-storage-apply checks the disk again
 * before it writes anything.
 */
function WriteReview({
  reviewLabel,
  runLabel,
  serial,
  review,
  apply,
  csrf,
  onUnauthorized,
  onWritten,
}: Common & {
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
  const [busy, setBusy] = useState(false);

  const fail = (e: unknown) => {
    if (e instanceof ApiError && e.status === 401) onUnauthorized();
    // The server's message is the refusal reason here (wrong sudo password, mounted,
    // a storage label); the page-level wording of explain() would hide it.
    else if (e instanceof ApiError) setError(e.message);
    else setError(explain(e instanceof Error ? e : new Error(String(e))));
  };
  // The typed serial and the sudo password never outlive one review.
  const forget = () => {
    setTyped('');
    setPassword('');
  };
  const doReview = async () => {
    setBusy(true);
    setError(null);
    setOutcome(null);
    forget();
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
    try {
      if (plan.step_up_required) await stepUp(password, csrf);
      setOutcome(await apply(plan.token));
      onWritten?.();
    } catch (e) {
      fail(e);
    } finally {
      // The token is single-use: any attempt needs a fresh review.
      setPlan(null);
      forget();
      setBusy(false);
    }
  };

  return (
    <div className="storage-write">
      {!plan && outcome?.outcome !== 'succeeded' && (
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
              forget();
            }}
          >
            Cancel
          </button>
        </form>
      )}
      {outcome && (
        <div role="status">
          <p>
            {outcome.outcome === 'succeeded'
              ? 'Done.'
              : outcome.outcome === 'failed'
                ? 'Not done.'
                : 'Uncertain.'}{' '}
            {outcome.message}
          </p>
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
  const serial = confirmSerial(disk);
  if (serial === null) {
    return (
      <p className="banner" role="status">
        The partition table cannot be written from here. {NO_SERIAL}
      </p>
    );
  }
  if ('refused' in target) {
    return (
      <p className="banner" role="status">
        The partition table cannot be written from here. {target.refused}
      </p>
    );
  }
  const body = { ...target, disk_bytes: disk.size_bytes ?? 0, parts };
  return (
    <WriteReview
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
  const serial = disk ? confirmSerial(disk) : null;
  return (
    <div className="ext4-format">
      <h3 className="subhead">Format as ext4</h3>
      {busy ? (
        <p className="muted">Not offered: {busy}</p>
      ) : 'refused' in target ? (
        <p className="banner" role="status">
          This cannot be formatted from here. {target.refused}
        </p>
      ) : serial === null ? (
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
