// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { useState, useSyncExternalStore } from 'react';
import {
  ApiError,
  applyExt4Format,
  applyLVMCreate,
  applyMount,
  applyPartitionWrite,
  applyUnmount,
  planExt4Format,
  planLVMCreate,
  planMount,
  planPartitionWrite,
  planUnmount,
  stepUp,
  type LVMCreateBody,
  type FormatFilesystem,
  type StorageWriteOutcome,
  type StorageWritePlan,
} from '../api';
import { formatBytes } from '../format';
import type { StorageEdge, StorageNode } from '../storageModel';
import {
  checkedOutcome,
  confirmSerial,
  containingDisk,
  LVM_PROFILES,
  lvmCandidates,
  lvmCountProblem,
  looksFormattable,
  onUncertainWrite,
  setUncertainWrite,
  suggestMountPath,
  uncertainWrite,
  validLVMName,
  validMountPath,
  writeTarget,
  type LVMProfile,
} from '../storageWrite';
import { explain } from '../useData';

/** The filesystems the page offers to make; the helper accepts these three only. */
const FORMAT_CHOICES: { id: FormatFilesystem; name: string; text: string }[] = [
  { id: 'ext4', name: 'ext4', text: 'ext4 (general purpose)' },
  { id: 'xfs', name: 'XFS', text: 'XFS (large files)' },
  { id: 'btrfs', name: 'Btrfs', text: 'Btrfs (one device, snapshots)' },
];

/** The filesystems hc-storage-apply mounts (it reads which from the superblock itself). */
const MOUNTABLE = new Set(['ext4', 'xfs', 'btrfs']);

/** Why an erasing write is withheld: there is no single label serial to type. */
const NO_SERIAL =
  'The disk does not report exactly one serial of its own (an NVMe controller serial does not count), so there is no label serial to confirm the write with.';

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
  gates,
  reviewLabel,
  runLabel,
  serial,
  serials,
  review,
  apply,
  csrf,
  onUnauthorized,
  onWritten,
}: Common & {
  /** The disks the write goes to: an uncertain result blocks new reviews of each. */
  gates: string[];
  reviewLabel: string;
  runLabel: string;
  /**
   * What the person types to confirm a destructive write: the serial on the disk label.
   * Undefined for a change that erases nothing (mount, unmount): the sudo password is enough.
   */
  serial?: string | undefined;
  /** A multi-disk write: the label serial of every disk it erases, each typed (ADR 0019 C-3-1). */
  serials?: string[] | undefined;
  review: () => Promise<StorageWritePlan>;
  apply: (token: string) => Promise<StorageWriteOutcome>;
}) {
  const [plan, setPlan] = useState<StorageWritePlan | null>(null);
  const wanted = serials ?? (serial !== undefined ? [serial] : []);
  const [typed, setTyped] = useState<string[]>([]);
  const confirmed = wanted.every((w, i) => (typed[i] ?? '').trim() === w);
  const [password, setPassword] = useState('');
  const [outcome, setOutcome] = useState<StorageWriteOutcome | null>(null);
  const [error, setError] = useState<string | null>(null);
  // The write may have run but its result is not known (an uncertain outcome, or
  // no usable answer). No new review of its disks, by any form on the page, until
  // the person has checked them.
  const unknown = useSyncExternalStore(
    onUncertainWrite,
    () => gates.map(uncertainWrite).find((m) => m !== null) ?? null,
  );
  const [refresh, setRefresh] = useState<Refresh>('unknown');
  const [busy, setBusy] = useState(false);
  const setUnknown = (m: string | null) => {
    for (const g of gates) setUncertainWrite(g, m);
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
  // The typed serial and the sudo password never outlive one review.
  const forget = () => {
    setTyped([]);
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
      if (sent && !answered) {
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
      forget();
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
            Check {gates.length > 1 ? 'the disks' : 'the disk'} there before you review anything on{' '}
            {gates.length > 1 ? 'them' : 'it'} again.
          </p>
          <button
            type="button"
            onClick={() => {
              setUnknown(null);
              setOutcome(null);
            }}
          >
            I have checked the {gates.length > 1 ? 'disks' : 'disk'}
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
          {plan.usable_bytes !== undefined && (
            <p>
              Usable size: {formatBytes(plan.usable_bytes)}
              {plan.cache_bytes ? ` · cache ${formatBytes(plan.cache_bytes)}` : ''}
            </p>
          )}
          {plan.fstab_line && (
            <p>
              Line in /etc/fstab: <span className="mono">{plan.fstab_line}</span>
            </p>
          )}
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
          {serials === undefined && serial !== undefined && (
            <label>
              Type the serial printed on the disk&apos;s label (<span className="mono">{serial}</span>){' '}
              <input
                value={typed[0] ?? ''}
                onChange={(e) => setTyped([e.target.value])}
                autoComplete="off"
                required
              />
            </label>
          )}
          {serials !== undefined && (
            <fieldset>
              <legend>
                Type the serial printed on each disk&apos;s label. Everything on these disks is erased.
              </legend>
              {serials.map((s, i) => (
                <label key={`${i}-${s}`} className="storage-write-serial">
                  <span className="mono">{s}</span>{' '}
                  <input
                    aria-label={`Serial of disk ${i + 1} (${s})`}
                    value={typed[i] ?? ''}
                    onChange={(e) =>
                      setTyped((cur) => {
                        const next = [...cur];
                        next[i] = e.target.value;
                        return next;
                      })
                    }
                    autoComplete="off"
                    required
                  />
                </label>
              ))}
            </fieldset>
          )}{' '}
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
          <button type="submit" disabled={busy || !confirmed}>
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
      gates={[disk.id]}
      key={JSON.stringify([body, serial])}
      reviewLabel="Review writing this partition table"
      runLabel="Write partition table"
      serial={serial}
      review={() => planPartitionWrite(common.csrf, body)}
      apply={(token) => applyPartitionWrite(common.csrf, { ...body, token })}
      {...common}
    />
  );
}

/** Format a whole disk or a partition as ext4, XFS or Btrfs. ext4.format. */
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
  const [fs, setFs] = useState<FormatFilesystem>('ext4');
  // mkfs.xfs and mkfs.btrfs do not overwrite a filesystem; the helper refuses too.
  const signed = Boolean(node.filesystem_type);
  const name = FORMAT_CHOICES.find((c) => c.id === fs)?.name ?? fs;
  return (
    <div className="ext4-format">
      <h3 className="subhead">Format</h3>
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
              It carries a {node.filesystem_type} signature. Formatting as ext4 erases it and everything
              stored in it. XFS and Btrfs do not overwrite an existing filesystem.
            </p>
          )}
          <p>
            <label>
              Filesystem{' '}
              <select value={fs} onChange={(e) => setFs(e.target.value as FormatFilesystem)}>
                {FORMAT_CHOICES.map((c) => (
                  <option key={c.id} value={c.id} disabled={signed && c.id !== 'ext4'}>
                    {c.text}
                  </option>
                ))}
              </select>
            </label>
          </p>
          <WriteReview
            gates={[disk?.id ?? node.id]}
            key={JSON.stringify([target, fs, serial])}
            reviewLabel={`Review formatting as ${name}`}
            runLabel={`Format as ${name}`}
            serial={serial}
            review={() => planExt4Format(common.csrf, target, fs)}
            apply={(token) => applyExt4Format(common.csrf, { ...target, token }, fs)}
            {...common}
          />
        </>
      )}
    </div>
  );
}

/**
 * S4: mount an ext4, XFS or Btrfs disk or partition under /mnt or /srv now and at every boot, or
 * remove such a mount. storage.mount. hc-storage-apply reads the filesystem UUID,
 * writes one /etc/fstab line it marks as its own, and has systemd mount it.
 */
export function MountPanel({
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
  const [path, setPath] = useState(() => suggestMountPath((disk && confirmSerial(disk)) ?? ''));
  const [readOnly, setReadOnly] = useState(false);

  if (node.mountpoint) {
    const mounted = node.mountpoint;
    return (
      <div className="storage-mount">
        <h3 className="subhead">Mount</h3>
        {validMountPath(mounted) ? (
          <>
            <p>
              Mounted at <span className="mono">{mounted}</span>. Only a mount that Homelab Control added can
              be removed here.
            </p>
            <WriteReview
              gates={[disk?.id ?? node.id]}
              key={`unmount-${mounted}`}
              reviewLabel="Review unmounting"
              runLabel="Unmount"
              review={() => planUnmount(common.csrf, mounted)}
              apply={(token) => applyUnmount(common.csrf, mounted, token)}
              {...common}
            />
          </>
        ) : (
          <p className="muted">
            Mounted at <span className="mono">{mounted}</span>. Mounts outside /mnt and /srv are not managed
            here.
          </p>
        )}
      </div>
    );
  }
  if (!MOUNTABLE.has(node.filesystem_type ?? '')) return null;
  const target = writeTarget(node, disk);
  const pathOk = validMountPath(path);
  const body = 'refused' in target ? null : { ...target, path, read_only: readOnly };
  return (
    <div className="storage-mount">
      <h3 className="subhead">Mount</h3>
      {'refused' in target ? (
        <p className="banner" role="status">
          This cannot be mounted from here. {target.refused}
        </p>
      ) : (
        <>
          <p>
            <label>
              Mount point{' '}
              <input
                value={path}
                onChange={(e) => setPath(e.target.value.trim())}
                aria-invalid={!pathOk}
                aria-describedby="mount-path-rule"
                autoComplete="off"
                spellCheck={false}
              />
            </label>{' '}
            <label>
              <input type="checkbox" checked={readOnly} onChange={(e) => setReadOnly(e.target.checked)} />{' '}
              Read-only
            </label>
          </p>
          <p id="mount-path-rule" className={pathOk ? 'muted' : 'banner'} role={pathOk ? undefined : 'alert'}>
            One to three plain names under /mnt or /srv, for example /mnt/media. A missing folder is created;
            an existing one must be empty.
          </p>
          {pathOk && body && (
            <WriteReview
              gates={[disk?.id ?? node.id]}
              key={JSON.stringify(body)}
              reviewLabel="Review mounting"
              runLabel="Mount"
              review={() => planMount(common.csrf, body)}
              apply={(token) => applyMount(common.csrf, { ...body, token })}
              {...common}
            />
          )}
        </>
      )}
    </div>
  );
}

/**
 * S3: an LVM RAID volume group on blank whole disks, with one RAID logical volume and,
 * optionally, an SSD as its cache. storage.lvm. Every chosen disk is erased; the
 * person types the label serial of every disk that is erased (ADR 0019 C-3-1).
 */
export function LVMCreate({
  nodes,
  edges,
  ...common
}: Common & {
  nodes: StorageNode[];
  edges: StorageEdge[];
}) {
  const candidates = lvmCandidates(nodes, edges);
  const [chosen, setChosen] = useState<string[]>([]);
  const [cache, setCache] = useState('');
  const [profile, setProfile] = useState<LVMProfile>('raid6');
  const [vg, setVG] = useState('storage');
  const [lv, setLV] = useState('data');
  const [writeback, setWriteback] = useState(false);
  const cacheDisk = candidates.find((c) => c.node.id === cache && !chosen.includes(c.node.id));
  // An SSD that stops being available is forgotten, so it cannot come back
  // selected, with writeback on, without the person choosing it again.
  if (cache !== '' && !cacheDisk) {
    setCache('');
    setWriteback(false);
  }

  if (candidates.length < 2) {
    return (
      <p className="muted">
        Not offered: an LVM RAID group needs at least two blank whole disks (no partitions, filesystem or
        mount). {candidates.length === 1 ? 'One is present.' : 'None is present.'}
      </p>
    );
  }
  const data = candidates.filter((c) => chosen.includes(c.node.id));
  const erased = [...data, ...(cacheDisk ? [cacheDisk] : [])];
  const countProblem = lvmCountProblem(profile, data.length);
  const namesOk = validLVMName(vg) && validLVMName(lv);
  const body: LVMCreateBody | null =
    countProblem || !namesOk
      ? null
      : {
          vg,
          lv,
          profile,
          disks: data.map((c) => c.target),
          ...(cacheDisk ? { cache: cacheDisk.target } : {}),
          writeback: Boolean(cacheDisk) && writeback,
        };
  const toggle = (id: string) =>
    setChosen((cur) => (cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id]));
  return (
    <div className="storage-lvm">
      <fieldset>
        <legend>Disks to erase</legend>
        {candidates.map((c) => (
          <label key={c.node.id} className="storage-lvm-disk">
            <input
              type="checkbox"
              checked={chosen.includes(c.node.id)}
              onChange={() => toggle(c.node.id)}
              disabled={c.node.id === cache}
            />{' '}
            <span className="mono">{c.serial}</span> · {formatBytes(c.node.size_bytes)}
            {c.node.smart?.model ? ` · ${c.node.smart.model}` : ''}
          </label>
        ))}
      </fieldset>
      <p>
        <label>
          RAID type{' '}
          <select value={profile} onChange={(e) => setProfile(e.target.value as LVMProfile)}>
            {LVM_PROFILES.map((p) => (
              <option key={p.id} value={p.id}>
                {p.text}
              </option>
            ))}
          </select>
        </label>
      </p>
      <p>
        <label>
          Volume group name{' '}
          <input
            value={vg}
            onChange={(e) => setVG(e.target.value.trim())}
            aria-invalid={!validLVMName(vg)}
            aria-describedby="lvm-name-rule"
            autoComplete="off"
            spellCheck={false}
          />
        </label>{' '}
        <label>
          Volume name{' '}
          <input
            value={lv}
            onChange={(e) => setLV(e.target.value.trim())}
            aria-invalid={!validLVMName(lv)}
            aria-describedby="lvm-name-rule"
            autoComplete="off"
            spellCheck={false}
          />
        </label>
      </p>
      <p id="lvm-name-rule" className={namesOk ? 'muted' : 'banner'} role={namesOk ? undefined : 'alert'}>
        Names are 1 to 31 lowercase letters, digits and _, starting with a letter.
      </p>
      <p>
        <label>
          SSD cache (optional){' '}
          <select value={cache} onChange={(e) => setCache(e.target.value)}>
            <option value="">No cache</option>
            {candidates
              .filter((c) => !chosen.includes(c.node.id))
              .map((c) => (
                <option key={c.node.id} value={c.node.id}>
                  {c.serial} · {formatBytes(c.node.size_bytes)}
                </option>
              ))}
          </select>
        </label>{' '}
        {cacheDisk && (
          <label>
            <input type="checkbox" checked={writeback} onChange={(e) => setWriteback(e.target.checked)} />{' '}
            Writeback (faster writes; data not yet on the RAID is lost if the SSD fails)
          </label>
        )}
      </p>
      {countProblem ? (
        <p className="muted">{countProblem}</p>
      ) : (
        body && (
          <WriteReview
            gates={erased.map((c) => c.node.id)}
            key={JSON.stringify([body, erased.map((c) => c.serial)])}
            reviewLabel="Review creating this volume group"
            runLabel={`Erase ${erased.length} disks and create`}
            serials={erased.map((c) => c.serial)}
            review={() => planLVMCreate(common.csrf, body)}
            apply={(token) => applyLVMCreate(common.csrf, { ...body, token })}
            {...common}
          />
        )
      )}
    </div>
  );
}
