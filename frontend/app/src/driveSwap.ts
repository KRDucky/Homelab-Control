// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Decisions of the guided drive swap. Every prompt to touch hardware follows
// an observation (the inventory, zpool status, mdadm --detail, btrfs replace
// status), never a timer and never only the user's word.

import type { BtrfsFilesystem, MdadmDetail, ZFSPool } from './api';
import { labelSerial } from './storageModel';
import type { StorageInventory, StorageNode } from './storageModel';

export type SwapTechnology = 'zfs' | 'md' | 'btrfs';

export { labelSerial } from './storageModel';

function wholeDisks(inv: StorageInventory): StorageNode[] {
  return inv.graph.nodes.filter((n) => n.kind === 'block' && n.persistent_id);
}

/** Persistent identities of every whole disk now present. */
export function diskIdentities(inv: StorageInventory): string[] {
  return wholeDisks(inv).map((n) => n.persistent_id as string);
}

/** Label serial of every whole disk now present, by persistent identity. */
export function diskLabels(inv: StorageInventory): Record<string, string> {
  return Object.fromEntries(wholeDisks(inv).map((n) => [n.persistent_id as string, labelSerial(n)]));
}

/** Whether a disk with this persistent identity is present. */
export function isPresent(inv: StorageInventory, persistentId: string): boolean {
  return wholeDisks(inv).some((n) => n.persistent_id === persistentId);
}

/** No partitions, no claim (pool, array, LVM ...), not mounted. */
function looksUnused(inv: StorageInventory, n: StorageNode): boolean {
  const { edges, claims } = inv.graph;
  return (
    !n.mountpoint &&
    !n.filesystem_type &&
    !edges.some((e) => e.from === n.id && (e.kind === 'contains' || e.kind === 'used-by')) &&
    !claims.some((c) => c.node === n.id)
  );
}

/**
 * Disks that could be the new drive: whole, with a persistent identity, not the
 * old drive, apparently unused, and at least as large. Disks that appeared
 * since `baseline` was taken come first. The server checks blankness again by
 * reading the disk itself before anything runs.
 */
export function newDiskCandidates(
  inv: StorageInventory,
  old: StorageNode,
  baseline: readonly string[] | null,
): { node: StorageNode; appeared: boolean }[] {
  return wholeDisks(inv)
    .filter((n) => n.persistent_id !== old.persistent_id && looksUnused(inv, n))
    .filter((n) => !old.size_bytes || !n.size_bytes || n.size_bytes >= old.size_bytes)
    .map((n) => ({ node: n, appeared: baseline !== null && !baseline.includes(n.persistent_id as string) }))
    .sort((a, b) => Number(b.appeared) - Number(a.appeared));
}

export interface RebuildState {
  /** done: safe to go on; running: wait; problem: stop and look. */
  phase: 'running' | 'done' | 'problem';
  text: string;
  percent?: number | undefined;
}

/** zpool replace: done when no resilver runs, no replacing vdev is left and the pool is ONLINE. */
export function zfsRebuild(pool: ZFSPool | undefined): RebuildState {
  if (!pool) return { phase: 'problem', text: 'The pool is not listed by zpool status.' };
  const scan = pool.scan ?? '';
  const pct = /([\d.]+)% done/.exec(scan);
  if (scan.includes('resilver in progress') || pool.vdevs.some((v) => v.name.startsWith('replacing'))) {
    return { phase: 'running', text: scan || 'Resilvering.', percent: pct ? Number(pct[1]) : undefined };
  }
  if (pool.health !== 'ONLINE') {
    return {
      phase: 'problem',
      text: `The resilver is not running and the pool is ${pool.health}. ${scan}`.trim(),
    };
  }
  return { phase: 'done', text: scan || 'The pool is ONLINE.' };
}

/** mdadm: done when no rebuild runs and the array is neither degraded nor recovering. */
export function mdRebuild(array: MdadmDetail | undefined): RebuildState {
  if (!array) return { phase: 'problem', text: 'The array is not listed by mdadm --detail.' };
  const state = array.state ?? '';
  if (array.progress || /recovering|resyncing|reshaping/.test(state)) {
    const pct = /(\d+)%/.exec(array.progress ?? '');
    return { phase: 'running', text: array.progress || state, percent: pct ? Number(pct[1]) : undefined };
  }
  if (/degraded|FAILED|inactive/.test(state)) {
    return { phase: 'problem', text: `The rebuild is not running and the array is "${state}".` };
  }
  return { phase: 'done', text: `The array is "${state}".` };
}

/** btrfs replace status: done only when it says finished. */
export function btrfsRebuild(fs: BtrfsFilesystem | undefined): RebuildState {
  const r = fs?.replace;
  if (!fs || !r) return { phase: 'problem', text: 'btrfs replace status could not be read.' };
  switch (r.state) {
    case 'running':
      return { phase: 'running', text: r.text, percent: r.percent };
    case 'finished':
      return { phase: 'done', text: r.text };
    default:
      return { phase: 'problem', text: r.text };
  }
}
