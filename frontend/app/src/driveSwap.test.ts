// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it } from 'vitest';
import {
  btrfsRebuild,
  diskIdentities,
  diskLabels,
  isPresent,
  labelSerial,
  mdRebuild,
  newDiskCandidates,
  zfsRebuild,
} from './driveSwap';
import type { StorageInventory, StorageNode } from './storageModel';

const GiB = 1024 ** 3;
const disk = (
  name: string,
  serial: string,
  size = 2 * GiB,
  extra: Partial<StorageNode> = {},
): StorageNode => ({
  id: `block:${name}`,
  kind: 'block',
  name,
  persistent_id: `serial:${serial}`,
  identifiers: [{ kind: 'serial', value: serial, source: 'sysfs', ambiguous: false }],
  identity_status: 'observed',
  size_bytes: size,
  evidence: [],
  ...extra,
});

function inventory(
  nodes: StorageNode[],
  edges: StorageInventory['graph']['edges'] = [],
  claims: StorageInventory['graph']['claims'] = [],
) {
  return {
    collected_at: '',
    read_only: true,
    snapshot_persisted: false,
    graph: { nodes, edges, claims, status: 'ok', notes: [] },
  } as StorageInventory;
}

const old = disk('vdb', 'OLD');

describe('guided swap: which disk is the new one', () => {
  it('prefers a disk that appeared since the user was asked to insert it', () => {
    const before = inventory([old, disk('vdc', 'SPARE')]);
    const after = inventory([old, disk('vdc', 'SPARE'), disk('vdd', 'NEW')]);
    const got = newDiskCandidates(after, old, diskIdentities(before));
    expect(got.map((c) => [c.node.name, c.appeared])).toEqual([
      ['vdd', true],
      ['vdc', false],
    ]);
  });

  it('never offers the old disk, a used, a mounted, a formatted or a smaller disk', () => {
    const inv = inventory(
      [
        old,
        disk('vde', 'PARTED'),
        { ...disk('vde1', 'P1'), kind: 'partition' },
        disk('vdf', 'POOL'),
        disk('vdg', 'MOUNTED', 2 * GiB, { mountpoint: '/srv' }),
        disk('vdh', 'FS', 2 * GiB, { filesystem_type: 'ext4' }),
        disk('vdi', 'SMALL', 1 * GiB),
        disk('vdj', 'OK'),
      ],
      [
        {
          from: 'block:vde',
          to: 'block:vde1',
          kind: 'contains',
          evidence: { source: '', confidence: 'observed' },
        },
      ],
      [{ node: 'block:vdf', technology: 'zfs', evidence: { source: '', confidence: 'observed' } }],
    );
    expect(newDiskCandidates(inv, old, null).map((c) => c.node.name)).toEqual(['vdj']);
  });

  it('tracks presence by persistent identity, not kernel name', () => {
    const inv = inventory([disk('sdz', 'OLD')]);
    expect(isPresent(inv, 'serial:OLD')).toBe(true);
    expect(isPresent(inv, 'serial:GONE')).toBe(false);
    expect(labelSerial(old)).toBe('OLD');
  });

  // HC-016 (owner 2026-12-21): a disk is named by the serial on its label,
  // also when it is keyed by WWN or NVMe UUID.
  it('names WWN and NVMe disks by their label serial', () => {
    const wwn = disk('sdq', 'ZL0WWN01', 2 * GiB, { persistent_id: 'wwn:naa.5000cca252c8d2a1' });
    const nvme = disk('nvme1n1', 'unused', 2 * GiB, {
      persistent_id: 'nvme-uuid:uuid.12345678-1234-1234-1234-123456789abc',
      identifiers: [{ kind: 'controller-serial', value: 'S6NVME0001', source: 'sysfs', ambiguous: false }],
    });
    expect(labelSerial(wwn)).toBe('ZL0WWN01');
    expect(labelSerial(nvme)).toBe('S6NVME0001');
    expect(diskLabels(inventory([wwn, nvme]))).toEqual({
      'wwn:naa.5000cca252c8d2a1': 'ZL0WWN01',
      'nvme-uuid:uuid.12345678-1234-1234-1234-123456789abc': 'S6NVME0001',
    });
  });
});

describe('guided swap: when the rebuild is done', () => {
  const vdev = (name: string, state = 'ONLINE') => ({ name, depth: 2, state });
  it('ZFS waits while resilvering or while a replacing vdev is left', () => {
    expect(
      zfsRebuild({
        name: 'tank',
        health: 'DEGRADED',
        scan: 'resilver in progress since Mon; 1.2G scanned, 40.5% done',
        vdevs: [vdev('replacing-0', 'DEGRADED')],
      }),
    ).toMatchObject({ phase: 'running', percent: 40.5 });
    expect(
      zfsRebuild({ name: 'tank', health: 'ONLINE', scan: 'resilvered 50M', vdevs: [vdev('replacing-0')] })
        .phase,
    ).toBe('running');
    expect(
      zfsRebuild({
        name: 'tank',
        health: 'ONLINE',
        scan: 'resilvered 50M in 00:00:02',
        vdevs: [vdev('virtio-NEW')],
      }).phase,
    ).toBe('done');
    expect(zfsRebuild({ name: 'tank', health: 'DEGRADED', vdevs: [] }).phase).toBe('problem');
    expect(zfsRebuild(undefined).phase).toBe('problem');
  });

  it('md waits for the rebuild and refuses a degraded idle array', () => {
    const a = { device: '/dev/md0', members: [] };
    expect(
      mdRebuild({ ...a, state: 'clean, degraded, recovering', progress: 'Rebuild Status : 37% complete' }),
    ).toMatchObject({
      phase: 'running',
      percent: 37,
    });
    expect(mdRebuild({ ...a, state: 'clean, degraded' }).phase).toBe('problem');
    expect(mdRebuild({ ...a, state: 'clean' }).phase).toBe('done');
  });

  it('Btrfs is done only when replace status says finished', () => {
    const fs = {
      mountpoint: '/srv/bt',
      mounts: [],
      overall: {},
      profiles: [],
      devices: [],
      scrub: {},
      subvolumes: [],
    };
    expect(
      btrfsRebuild({ ...fs, replace: { state: 'running', percent: 12.3, text: '12.3% done' } }),
    ).toMatchObject({
      phase: 'running',
      percent: 12.3,
    });
    expect(btrfsRebuild({ ...fs, replace: { state: 'finished', text: 'finished' } }).phase).toBe('done');
    expect(btrfsRebuild({ ...fs, replace: { state: 'canceled', text: 'canceled at 0.0%' } }).phase).toBe(
      'problem',
    );
    expect(btrfsRebuild({ ...fs }).phase).toBe('problem');
  });
});
