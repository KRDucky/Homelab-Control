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

function serialOf(disk: StorageNode): string | undefined {
  return (disk.identifiers ?? []).find((i) => i.kind === 'serial' && !i.ambiguous)?.value;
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
    .filter((name) => NAME.test(name) && (node === disk ? !ANY_PART.test(name) : PART.test(name)));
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

/**
 * The serial printed on the disk's label, for the typed confirmation of a
 * write: only an observed, unambiguous serial. Never a fallback to another
 * identifier, which a person cannot read off the disk.
 */
export function observedSerial(disk: StorageNode): string | undefined {
  const serials = (disk.identifiers ?? []).filter((i) => i.kind === 'serial');
  if (serials.length !== 1 || serials[0]?.ambiguous || !serials[0]?.value) return undefined;
  return serials[0].value;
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

/**
 * A write to this disk whose result is not known (uncertain, or the answer was lost). No
 * new review of the disk is offered until the person says they have checked it. Kept per
 * disk in this tab's session storage, so it survives the form being redrawn, another disk
 * being selected and a reload. It holds the message only, never anything typed.
 */
export function uncertainWrite(disk: string): string | null {
  try {
    return window.sessionStorage.getItem(GATE + disk);
  } catch {
    return gateMemory.get(disk) ?? null;
  }
}

export function setUncertainWrite(disk: string, message: string | null): void {
  try {
    if (message === null) window.sessionStorage.removeItem(GATE + disk);
    else window.sessionStorage.setItem(GATE + disk, message);
    return;
  } catch {
    // Session storage unavailable: keep the gate for the life of this page.
  }
  if (message === null) gateMemory.delete(disk);
  else gateMemory.set(disk, message);
}
