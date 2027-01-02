// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// S2: which /dev/disk/by-id path and persist identity a storage write names.
// The rules mirror the server: the by-id grammar of hc-storage-apply
// (storageapply/grammar.go) and the broker's check that the path agrees with
// the identity (ext4IdentityAgrees). The server checks everything again; this
// only decides whether the page offers the write and what it sends.

import { ApiError, type StorageWriteOutcome, type StorageWriteTarget } from './api';
import type { StorageEdge, StorageInventory, StorageNode } from './storageModel';

const BY_ID = '/dev/disk/by-id/';
const NAME =
  /^(wwn-0x[0-9a-fA-F]{16}|wwn-0x[0-9a-fA-F]{32}|nvme-eui\.[0-9a-fA-F]{16}|nvme-uuid\.[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|ata-[A-Za-z0-9._-]+|scsi-[A-Za-z0-9._-]+|virtio-[A-Za-z0-9._-]+)(-part[1-9][0-9]{0,2})?$/;
/** Any -part<digits> ending; only the canonical one (1-999, no leading zero) is a partition. */
const ANY_PART = /-part[0-9]+$/;
const PART = /-part[1-9][0-9]{0,2}$/;
const SERIAL = /^[A-Za-z0-9][A-Za-z0-9._-]{2,63}$/;
/** Preferred order when a disk has several usable names. */
const ORDER = ['wwn-0x', 'nvme-uuid.', 'nvme-eui.', 'ata-', 'scsi-', 'virtio-'];

export type WriteTarget = StorageWriteTarget | { refused: string };

function path(value: string): string {
  return value.startsWith('/') ? value : BY_ID + value;
}

/**
 * The serial printed on the disk's label, which the person types to confirm a write that
 * erases it: the one serial identifier that is not ambiguous, not an NVMe controller serial
 * (shared by its namespaces) and not blank. Null when there is not exactly one; the page then
 * withholds the write. A persistent id or kernel name is never offered as the text to type.
 */
export function confirmSerial(disk: StorageNode): string | null {
  const values = new Set(
    (disk.identifiers ?? [])
      .filter((i) => i.kind === 'serial' && !i.ambiguous && i.scope !== 'controller')
      .map((i) => i.value.trim())
      .filter((v) => v !== ''),
  );
  return values.size === 1 ? ([...values][0] as string) : null;
}

function serialOf(disk: StorageNode): string | undefined {
  return confirmSerial(disk) ?? undefined;
}

/** The helper's by-id rule (storageapply ValidByID / ValidWholeDiskByID). */
export function validByIDPath(p: string, wholeDisk: boolean): boolean {
  if (p.length < 20 || p.length > 128 || p.includes('..') || p.includes('//')) return false;
  if (!p.startsWith(BY_ID) || !NAME.test(p.slice(BY_ID.length))) return false;
  if (ANY_PART.test(p) && !PART.test(p)) return false;
  return !wholeDisk || !p.includes('-part');
}

/** The identity a by-id name carries, or null when it names none the server accepts. */
function identityOf(name: string, serial: string | undefined): Omit<StorageWriteTarget, 'by_id'> | null {
  const base = name.replace(PART, '');
  if (base.startsWith('wwn-0x')) return { identity_kind: 'wwn', identity_value: base.slice(4).toLowerCase() };
  if (base.startsWith('nvme-eui.'))
    return { identity_kind: 'wwn', identity_value: base.slice(9).toLowerCase() };
  if (base.startsWith('nvme-uuid.')) {
    return { identity_kind: 'nvme-uuid', identity_value: base.slice(10).toLowerCase() };
  }
  if (!serial || !SERIAL.test(serial)) return null;
  const rest = base.slice(base.indexOf('-') + 1);
  if (rest === serial || rest.endsWith(`_${serial}`) || rest.endsWith(`-${serial}`)) {
    return { identity_kind: 'serial', identity_value: serial };
  }
  return null;
}

/**
 * The write target for `node`, a whole disk or one of its partitions. `disk` is
 * the whole disk (the node itself for a disk); identifiers that name the disk
 * live on it, the -partN by-id name on the partition.
 */
export function writeTarget(node: StorageNode, disk: StorageNode | undefined): WriteTarget {
  if (!disk) return { refused: 'The disk that holds this partition is not in the inventory.' };
  if (disk.identity_status !== 'observed') {
    return {
      refused:
        disk.identity_status === 'ambiguous'
          ? 'Another device reports the same identity, so a write cannot be tied to this disk.'
          : 'This disk has no persistent identity, so a write cannot be tied to it.',
    };
  }
  const names = (node.identifiers ?? [])
    .filter((i) => i.kind === 'by-id' && !i.ambiguous)
    .map((i) => i.value.replace(/^\/dev\/disk\/by-id\//, ''))
    .filter((name) => validByIDPath(path(name), node === disk) && (node === disk) === !PART.test(name));
  if (names.length === 0) {
    return {
      refused:
        'No usable /dev/disk/by-id name was found. Run a storage probe; the page lists by-id names only after one.',
    };
  }
  const rank = (name: string) => {
    const i = ORDER.findIndex((prefix) => name.startsWith(prefix));
    return i < 0 ? ORDER.length : i;
  };
  const serial = serialOf(disk);
  for (const name of [...names].sort((a, b) => rank(a) - rank(b) || a.localeCompare(b))) {
    const identity = identityOf(name, serial);
    if (identity) return { by_id: path(name), ...identity };
  }
  return { refused: 'None of the by-id names agrees with the disk identity the server accepts.' };
}

/** The whole disk that contains `node`, or the node itself when it is a disk. */
export function containingDisk(
  node: StorageNode,
  nodes: Map<string, StorageNode>,
  edges: StorageEdge[],
): StorageNode | undefined {
  if (node.kind !== 'partition') return node;
  const edge = edges.find((e) => e.kind === 'contains' && e.to === node.id);
  return edge ? nodes.get(edge.from) : undefined;
}

/** Whether a node looks free to format: not mounted, no claim edge, no filesystem. */
export function looksFormattable(node: StorageNode, edges: StorageEdge[]): string | null {
  if (node.mountpoint) return `It is mounted at ${node.mountpoint}.`;
  if (edges.some((e) => e.from === node.id && e.kind === 'contains')) {
    return 'It has partitions. Format a partition, or write a new partition table first.';
  }
  if (edges.some((e) => e.from === node.id && e.kind === 'used-by')) return 'Another device uses it.';
  return null;
}

/**
 * Run `call`; while it is refused as rate-limited (429), wait and try again, at most
 * `retries` more times. After a write the broker may still hold its probe interval.
 */
export async function retryRateLimited<T>(
  call: () => Promise<T>,
  retries: number,
  wait: () => Promise<void>,
  onWait: () => void = () => undefined,
): Promise<T> {
  for (let left = retries; ; left--) {
    try {
      return await call();
    } catch (err) {
      if (!(err instanceof ApiError && err.status === 429) || left <= 0) throw err;
      onWait();
      await wait();
    }
  }
}

/** A selection belongs to one snapshot; move it to `next` when its node is still there. */
export function carrySelection(
  selected: { id: string; at: string } | null,
  next: StorageInventory,
): { id: string; at: string } | null {
  if (!selected || !next.graph.nodes.some((n) => n.id === selected.id)) return null;
  return { id: selected.id, at: next.collected_at };
}

const OUTCOMES = new Set(['succeeded', 'failed', 'uncertain']);

/**
 * The apply answer, or null when it is not a complete outcome (a truncated or empty body,
 * an unknown outcome word). A null answer after the request was sent is uncertain: the
 * write may have run.
 */
export function checkedOutcome(x: unknown): StorageWriteOutcome | null {
  if (typeof x !== 'object' || x === null) return null;
  const o = x as Record<string, unknown>;
  if (typeof o.outcome !== 'string' || !OUTCOMES.has(o.outcome) || typeof o.message !== 'string') return null;
  if (
    o.recovery !== undefined &&
    !(Array.isArray(o.recovery) && o.recovery.every((r) => typeof r === 'string'))
  )
    return null;
  return x as StorageWriteOutcome;
}

const GATE = 'hc.storage.uncertain.';
const gateMemory = new Map<string, string>();
const gateListeners = new Set<() => void>();

/**
 * A write to this disk whose result is not known (uncertain, or the answer was lost). No
 * new review of the disk is offered until the person says they have checked it. Kept per
 * disk in this tab's session storage, so it survives the form being redrawn, another disk
 * being selected and a reload. It holds the message only, never anything typed.
 */
export function uncertainWrite(disk: string): string | null {
  let stored: string | null = null;
  try {
    stored = window.sessionStorage.getItem(GATE + disk);
  } catch {
    // Session storage unavailable: only this page's own memory is left.
  }
  return stored ?? gateMemory.get(disk) ?? null;
}

export function setUncertainWrite(disk: string, message: string | null): void {
  gateMemory.delete(disk);
  try {
    if (message === null) window.sessionStorage.removeItem(GATE + disk);
    else window.sessionStorage.setItem(GATE + disk, message);
  } catch {
    // Session storage unavailable or full: keep the gate for the life of this page.
    if (message !== null) gateMemory.set(disk, message);
  }
  for (const changed of gateListeners) changed();
}

/** Calls `changed` whenever a gate is set or cleared, so every form on the page follows it. */
export function onUncertainWrite(changed: () => void): () => void {
  gateListeners.add(changed);
  return () => gateListeners.delete(changed);
}

/** The mount point grammar of hc-storage-apply (storageapply.ValidMountPath). */
const MOUNT_PATH = /^\/(mnt|srv)(\/[A-Za-z0-9][A-Za-z0-9._-]{0,63}){1,3}$/;

export function validMountPath(path: string): boolean {
  return MOUNT_PATH.test(path);
}

/** A first suggestion for a mount point: /mnt/disk-<end of the label serial>. */
export function suggestMountPath(serial: string): string {
  const tail = serial
    .replace(/[^A-Za-z0-9]/g, '')
    .slice(-8)
    .toLowerCase();
  return tail ? `/mnt/disk-${tail}` : '/mnt/data';
}

// S3: LVM RAID volume group (lvm.raid.create). The helper's rules: the names
// (storageapply.ValidLVMName) and each profile's minimum disks (lvmraid(7)).
export type LVMProfile = 'raid1' | 'raid5' | 'raid6' | 'raid10';

export const LVM_PROFILES: { id: LVMProfile; min: number; text: string }[] = [
  { id: 'raid6', min: 5, text: 'RAID6: survives two failed disks; two disks of space hold parity' },
  { id: 'raid5', min: 3, text: 'RAID5: survives one failed disk; one disk of space holds parity' },
  { id: 'raid10', min: 4, text: 'RAID10: mirrored pairs, striped; an even number of disks' },
  { id: 'raid1', min: 2, text: 'RAID1: every disk holds a full copy' },
];

const LVM_NAME = /^(?!snapshot|pvmove)[a-z][a-z0-9_]{0,30}$/;
const LVM_RESERVED = [
  '_cdata',
  '_cmeta',
  '_corig',
  '_cpool',
  '_cvol',
  '_imeta',
  '_iorig',
  '_mimage',
  '_mlog',
  '_pmspare',
  '_rimage',
  '_rmeta',
  '_tdata',
  '_tmeta',
  '_vdata',
  '_vdo',
  '_vorigin',
  '_wcorig',
];

export function validLVMName(name: string): boolean {
  return LVM_NAME.test(name) && !LVM_RESERVED.some((r) => name.includes(r));
}

/** Why `count` disks do not suit `profile`, or null. */
export function lvmCountProblem(profile: LVMProfile, count: number): string | null {
  const p = LVM_PROFILES.find((x) => x.id === profile);
  if (!p) return 'Choose a RAID type.';
  if (count < p.min) return `${profile} needs at least ${p.min} disks; ${count} chosen.`;
  if (count > 16) return 'At most 16 disks.';
  if (profile === 'raid10' && count % 2 !== 0) return 'raid10 needs an even number of disks.';
  return null;
}

/** A whole disk the page can offer for an LVM group, with its label serial. */
export interface LVMCandidate {
  node: StorageNode;
  target: StorageWriteTarget;
  serial: string;
}

/**
 * Whole disks that look blank: not mounted, no partitions, no filesystem or
 * other signature, not used by another device, and named by a by-id path the
 * server accepts. The helper checks each again before it writes.
 */
export function lvmCandidates(nodes: StorageNode[], edges: StorageEdge[]): LVMCandidate[] {
  const out: LVMCandidate[] = [];
  for (const node of nodes) {
    if (node.kind !== 'block' && node.kind !== 'disk') continue;
    if (node.filesystem_type || looksFormattable(node, edges)) continue;
    const target = writeTarget(node, node);
    if ('refused' in target || /-part[0-9]+$/.test(target.by_id)) continue;
    const serial = serialOf(node);
    if (!serial) continue;
    out.push({ node, target, serial });
  }
  return out;
}
