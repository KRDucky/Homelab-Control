// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { describe, expect, it, vi } from 'vitest';
import type { StorageNode } from './storageModel';
import { ApiError } from './api';
import {
  carrySelection,
  confirmSerial,
  containingDisk,
  looksFormattable,
  lvmCandidates,
  retryRateLimited,
  setUncertainWrite,
  uncertainWrite,
  validByIDPath,
  writeTarget,
} from './storageWrite';
import type { StorageInventory } from './storageModel';

function node(over: Partial<StorageNode>): StorageNode {
  return {
    id: 'block:8:0',
    kind: 'block',
    name: 'sda',
    identity_status: 'observed',
    evidence: [{ source: 'test', confidence: 'observed' }],
    ...over,
  };
}

const byId = (value: string) => ({
  kind: 'by-id',
  value,
  source: 'probe',
  scope: 'device' as const,
  ambiguous: false,
});
const serial = (value: string, ambiguous = false) => ({
  kind: 'serial',
  value,
  source: 'sysfs',
  scope: 'device' as const,
  ambiguous,
});

describe('writeTarget', () => {
  it('prefers the WWN name and sends it as udev spells it', () => {
    const d = node({
      identifiers: [
        serial('HCTESTB01'),
        byId('scsi-0QEMU_QEMU_HARDDISK_HCTESTB01'),
        byId('wwn-0x5000C500DEADBE01'),
      ],
    });
    expect(writeTarget(d, d)).toEqual({
      by_id: '/dev/disk/by-id/wwn-0x5000C500DEADBE01',
      identity_kind: 'wwn',
      identity_value: '0x5000c500deadbe01',
    });
  });

  it('ties a serial-bearing name to the disk serial', () => {
    const d = node({ identifiers: [serial('HCTESTA01'), byId('virtio-HCTESTA01')] });
    expect(writeTarget(d, d)).toEqual({
      by_id: '/dev/disk/by-id/virtio-HCTESTA01',
      identity_kind: 'serial',
      identity_value: 'HCTESTA01',
    });
  });

  // Codex review of #243, finding 2: -part0 and -part01 are no names udev builds;
  // neither a disk nor a partition is offered under one.
  it('never offers a noncanonical partition suffix', () => {
    const d = node({ identifiers: [serial('HCTESTA01'), byId('virtio-HCTESTA01-part01')] });
    expect(writeTarget(d, d)).toHaveProperty('refused');
    const z = node({ identifiers: [serial('HCTESTA01'), byId('virtio-HCTESTA01-part0')] });
    expect(writeTarget(z, z)).toHaveProperty('refused');
    const disk = node({ identifiers: [serial('HCTESTA01'), byId('virtio-HCTESTA01')] });
    const p = node({
      id: 'block:252:1',
      kind: 'partition',
      name: 'vda1',
      identifiers: [byId('virtio-HCTESTA01-part01')],
    });
    expect(writeTarget(p, disk)).toHaveProperty('refused');
    // Even when the serial itself ends that way, so the name would otherwise match it.
    const odd = node({ identifiers: [serial('HCTESTA01-part01'), byId('virtio-HCTESTA01-part01')] });
    expect(writeTarget(odd, odd)).toHaveProperty('refused');
    const oddPart = node({
      id: 'block:252:1',
      kind: 'partition',
      name: 'vda1',
      identifiers: [byId('virtio-HCTESTA01-part01')],
    });
    expect(writeTarget(oddPart, odd)).toHaveProperty('refused');
  });

  it('takes the -partN name from a partition and the identity from its disk', () => {
    const d = node({ identifiers: [serial('HCTESTA01'), byId('virtio-HCTESTA01')] });
    const p = node({
      id: 'block:252:1',
      kind: 'partition',
      name: 'vda1',
      identifiers: [byId('virtio-HCTESTA01-part1')],
    });
    expect(writeTarget(p, d)).toMatchObject({
      by_id: '/dev/disk/by-id/virtio-HCTESTA01-part1',
      identity_value: 'HCTESTA01',
    });
  });

  it('never names a partition for a whole-disk write', () => {
    const d = node({ identifiers: [serial('HCTESTA01'), byId('virtio-HCTESTA01-part1')] });
    expect(writeTarget(d, d)).toHaveProperty('refused');
  });

  it('refuses a disk whose identity another device reports', () => {
    const d = node({ identity_status: 'ambiguous', identifiers: [byId('virtio-HCTESTA01')] });
    expect(writeTarget(d, d)).toEqual({ refused: expect.stringContaining('same identity') });
  });

  it('refuses before a probe listed by-id names', () => {
    const d = node({ identifiers: [serial('HCTESTA01')] });
    expect(writeTarget(d, d)).toEqual({ refused: expect.stringContaining('storage probe') });
  });

  it('refuses a serial name that does not end in the disk serial', () => {
    const d = node({ identifiers: [serial('OTHER123'), byId('virtio-HCTESTA01')] });
    expect(writeTarget(d, d)).toHaveProperty('refused');
  });

  it('ignores names the helper grammar rejects', () => {
    const d = node({
      identifiers: [byId('usb-Generic_Flash_123'), byId('nvme-eui.0123456789abcdef0123456789abcdef')],
    });
    expect(writeTarget(d, d)).toHaveProperty('refused');
  });

  it('sends an NVMe UUID without the uuid. prefix', () => {
    const d = node({ identifiers: [byId('nvme-uuid.1B4E28BA-2FA1-11D2-883F-0016D3CCA427')] });
    expect(writeTarget(d, d)).toEqual({
      by_id: '/dev/disk/by-id/nvme-uuid.1B4E28BA-2FA1-11D2-883F-0016D3CCA427',
      identity_kind: 'nvme-uuid',
      identity_value: '1b4e28ba-2fa1-11d2-883f-0016d3cca427',
    });
  });
});

describe('confirmSerial and validByIDPath', () => {
  it('is the one device serial, never a fallback', () => {
    expect(confirmSerial(node({ identifiers: [serial('HCX01'), byId('virtio-HCX01')] }))).toBe('HCX01');
    // No serial: the persistent id or the kernel name is never offered.
    expect(
      confirmSerial(
        node({ persistent_id: 'wwn:naa.5000c500deadbe01', identifiers: [byId('wwn-0x5000c500deadbe01')] }),
      ),
    ).toBeNull();
    expect(confirmSerial(node({ identifiers: [serial('HCX01', true)] }))).toBeNull();
    expect(confirmSerial(node({ identifiers: [serial('   ')] }))).toBeNull();
    expect(
      confirmSerial(node({ identifiers: [{ ...serial('CTRL01'), scope: 'controller' as const }] })),
    ).toBeNull();
    expect(confirmSerial(node({ identifiers: [serial('HCX01'), serial('HCX02')] }))).toBeNull();
    // The same serial from two sources is still one serial.
    expect(
      confirmSerial(node({ identifiers: [serial('HCX01'), { ...serial('HCX01'), source: 'smart' }] })),
    ).toBe('HCX01');
  });

  it('follows the helper by-id rule', () => {
    const p = '/dev/disk/by-id/virtio-HCTESTA01';
    expect(validByIDPath(p, true)).toBe(true);
    expect(validByIDPath(p + '-part1', false)).toBe(true);
    expect(validByIDPath(p + '-part1', true)).toBe(false);
    expect(validByIDPath('/dev/disk/by-id/ata-' + 'A'.repeat(120), true)).toBe(false);
    expect(validByIDPath('/dev/disk/by-id/a-b', true)).toBe(false); // 19 bytes
    expect(validByIDPath('/dev/disk/by-id/ata-HC..X0123', true)).toBe(false);
    expect(validByIDPath('/dev/disk/by-id//ata-HCX0123456', true)).toBe(false);
    expect(validByIDPath('/dev/disk/by-id/virtio-HC-partner01', true)).toBe(false);
  });

  it('writeTarget skips names the helper would refuse', () => {
    // ata- ranks before virtio-, so the refused ata- name would be chosen without the rule.
    const long = `ata-${'Q'.repeat(110)}_HC.X01`; // agrees with the serial, but the path is over 128
    const d = node({ identifiers: [serial('HC.X01'), byId(long), byId('virtio-HC.X01')] });
    expect(writeTarget(d, d)).toEqual({
      by_id: '/dev/disk/by-id/virtio-HC.X01',
      identity_kind: 'serial',
      identity_value: 'HC.X01',
    });
  });
});

describe('lvmCandidates', () => {
  it('offers only disks with their own label serial', () => {
    const own = node({
      id: 'block:252:16',
      name: 'vdb',
      identifiers: [serial('HCRAID01'), byId('virtio-HCRAID01')],
    });
    const ctrl = node({
      id: 'block:259:0',
      name: 'nvme0n1',
      identifiers: [{ ...serial('CTRL01'), scope: 'controller' as const }, byId('nvme-eui.0025385b71b2e3a1')],
    });
    expect(lvmCandidates([own, ctrl], []).map((c) => [c.node.name, c.serial])).toEqual([['vdb', 'HCRAID01']]);
  });
});

describe('containingDisk and looksFormattable', () => {
  const d = node({});
  const p = node({ id: 'block:8:1', kind: 'partition', name: 'sda1' });
  const edges = [
    { from: d.id, to: p.id, kind: 'contains', evidence: { source: 'sysfs', confidence: 'observed' } },
  ];

  it('finds the disk of a partition', () => {
    expect(containingDisk(p, new Map([[d.id, d]]), edges)).toBe(d);
    expect(containingDisk(d, new Map(), edges)).toBe(d);
  });

  it('does not offer to format a mounted node or a disk with partitions', () => {
    expect(looksFormattable(node({ mountpoint: '/srv' }), [])).toMatch('/srv');
    expect(looksFormattable(d, edges)).toMatch('partitions');
    expect(looksFormattable(p, edges)).toBeNull();
  });
});

describe('retryRateLimited', () => {
  const limited = () => new ApiError(429, 'rate_limited', 'storage probe rate-limited; retry shortly');

  it('waits through a rate limit and returns the later result', async () => {
    const call = vi
      .fn()
      .mockRejectedValueOnce(limited())
      .mockRejectedValueOnce(limited())
      .mockResolvedValue('ok');
    const wait = vi.fn(async () => undefined);
    const onWait = vi.fn();
    await expect(retryRateLimited(call, 5, wait, onWait)).resolves.toBe('ok');
    expect(call).toHaveBeenCalledTimes(3);
    expect(wait).toHaveBeenCalledTimes(2);
    expect(onWait).toHaveBeenCalledTimes(2);
  });

  it('gives up after the retries and does not retry other errors', async () => {
    const wait = vi.fn(async () => undefined);
    await expect(retryRateLimited(vi.fn().mockRejectedValue(limited()), 2, wait)).rejects.toMatchObject({
      status: 429,
    });
    expect(wait).toHaveBeenCalledTimes(2);
    const other = vi.fn().mockRejectedValue(new ApiError(502, 'broker_error', 'x'));
    await expect(retryRateLimited(other, 5, wait)).rejects.toMatchObject({ status: 502 });
    expect(other).toHaveBeenCalledOnce();
  });
});

describe('carrySelection', () => {
  const inv = (ids: string[], at: string) =>
    ({ collected_at: at, graph: { nodes: ids.map((id) => node({ id })) } }) as unknown as StorageInventory;

  it('moves the selection to the new snapshot when the node is still there', () => {
    expect(carrySelection({ id: 'block:8:0', at: 't1' }, inv(['block:8:0'], 't2'))).toEqual({
      id: 'block:8:0',
      at: 't2',
    });
  });

  it('drops a selection whose node is gone', () => {
    expect(carrySelection({ id: 'block:8:1', at: 't1' }, inv(['block:8:0'], 't2'))).toBeNull();
    expect(carrySelection(null, inv(['block:8:0'], 't2'))).toBeNull();
  });
});

describe('uncertainWrite', () => {
  it('keeps the block when session storage is full, and clears it', () => {
    const full = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('full', 'QuotaExceededError');
    });
    setUncertainWrite('block:8:0', 'lost');
    full.mockRestore();
    expect(uncertainWrite('block:8:0')).toBe('lost');
    expect(uncertainWrite('block:8:16')).toBeNull();
    setUncertainWrite('block:8:0', null);
    expect(uncertainWrite('block:8:0')).toBeNull();
  });
});
