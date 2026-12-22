// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import type { StorageNode } from '../storageModel';
import { Ext4Format, PartitionWrite } from './StorageWrite';

const disk: StorageNode = {
  id: 'block:252:0',
  kind: 'block',
  name: 'vda',
  identity_status: 'observed',
  size_bytes: 2147483648,
  identifiers: [
    { kind: 'serial', value: 'HCTESTA01', source: 'sysfs', scope: 'device', ambiguous: false },
    { kind: 'by-id', value: 'virtio-HCTESTA01', source: 'probe', scope: 'device', ambiguous: false },
  ],
  evidence: [{ source: 'test', confidence: 'observed' }],
};
const parts = [{ start_bytes: 1048576, size_bytes: 268435456, filesystem: 'ext4' }];

const plan = {
  action: 'storage.partition.apply',
  risk: 'destructive',
  step_up_required: true,
  confirmation_required: true,
  token: 'v1.token',
  expires_at: '2026-12-22T00:00:00Z',
  identity_kind: 'serial',
  effect: 'Writes a new GPT to the disk.',
  consequences: ['Every partition on the disk is removed.'],
  warnings: null,
};

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it('reviews, takes the typed serial and the sudo password, then writes', async () => {
  const calls: { url: string; body: Record<string, unknown> }[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit) => {
      calls.push({ url, body: JSON.parse(String(init.body)) as Record<string, unknown> });
      if (url.endsWith('/partition/plan')) return json(plan);
      if (url.endsWith('/auth/step-up')) return json({ step_up_until: '2026-12-22T00:05:00Z' });
      return json({
        operation_id: 'op-1',
        action: plan.action,
        outcome: 'succeeded',
        message: 'The GPT was written.',
      });
    }),
  );
  const onWritten = vi.fn();
  render(
    <PartitionWrite
      disk={disk}
      parts={parts}
      csrf="c"
      onUnauthorized={() => undefined}
      onWritten={onWritten}
    />,
  );
  fireEvent.click(screen.getByRole('button', { name: 'Review writing this partition table' }));
  expect(await screen.findByText('Preview · nothing has been changed yet')).toBeTruthy();
  const write = screen.getByRole('button', { name: 'Write partition table' });
  expect((write as HTMLButtonElement).disabled).toBe(true);
  fireEvent.change(screen.getByLabelText(/Type the serial/), { target: { value: 'HCTESTA0' } });
  expect((write as HTMLButtonElement).disabled).toBe(true);
  fireEvent.change(screen.getByLabelText(/Type the serial/), { target: { value: 'HCTESTA01' } });
  fireEvent.change(screen.getByLabelText('Your sudo password'), { target: { value: 'pw' } });
  fireEvent.click(write);
  expect(await screen.findByText(/The GPT was written/)).toBeTruthy();
  expect(onWritten).toHaveBeenCalledOnce();
  expect(calls.map((c) => c.url.replace(/^.*\/api\/v1/, ''))).toEqual([
    '/storage/partition/plan',
    '/auth/step-up',
    '/storage/partition/apply',
  ]);
  expect(calls[0]?.body).toEqual({
    by_id: '/dev/disk/by-id/virtio-HCTESTA01',
    identity_kind: 'serial',
    identity_value: 'HCTESTA01',
    disk_bytes: 2147483648,
    parts,
    confirm: ['partition'],
  });
  expect(calls[2]?.body).toMatchObject({ token: 'v1.token', confirm: ['partition'] });
  expect(screen.queryByLabelText('Your sudo password')).toBeNull();
  // A finished write is not offered again: a new layout must be checked first.
  expect(screen.queryByRole('button', { name: 'Review writing this partition table' })).toBeNull();
});

it('drops the reviewed plan when the write is refused, so the next try reviews again', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      if (url.endsWith('/partition/plan')) return json({ ...plan, step_up_required: false });
      return json({ error: 'conflict', message: 'The disk changed since the review.' }, 409);
    }),
  );
  render(<PartitionWrite disk={disk} parts={parts} csrf="c" onUnauthorized={() => undefined} />);
  fireEvent.click(screen.getByRole('button', { name: 'Review writing this partition table' }));
  fireEvent.change(await screen.findByLabelText(/Type the serial/), { target: { value: 'HCTESTA01' } });
  fireEvent.click(screen.getByRole('button', { name: 'Write partition table' }));
  expect((await screen.findByRole('alert')).textContent).toBe('The disk changed since the review.');
  expect(screen.getByRole('button', { name: 'Review writing this partition table' })).toBeTruthy();
});

it('does not offer a write for a disk whose identity is shared', () => {
  render(
    <PartitionWrite
      disk={{ ...disk, identity_status: 'ambiguous' }}
      parts={parts}
      csrf="c"
      onUnauthorized={() => undefined}
    />,
  );
  expect(screen.queryByRole('button')).toBeNull();
  expect(screen.getByRole('status').textContent).toMatch('same identity');
});

it('formats a partition with the -partN name and the disk identity', async () => {
  const calls: Record<string, unknown>[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (_url: string, init: RequestInit) => {
      calls.push(JSON.parse(String(init.body)) as Record<string, unknown>);
      return json({ ...plan, action: 'ext4.format.apply' });
    }),
  );
  const part: StorageNode = {
    id: 'block:252:1',
    kind: 'partition',
    name: 'vda1',
    identity_status: 'observed',
    identifiers: [
      { kind: 'by-id', value: 'virtio-HCTESTA01-part1', source: 'probe', scope: 'device', ambiguous: false },
    ],
    evidence: [{ source: 'test', confidence: 'observed' }],
  };
  const edges = [
    { from: disk.id, to: part.id, kind: 'contains', evidence: { source: 'sysfs', confidence: 'observed' } },
  ];
  render(
    <Ext4Format
      node={part}
      nodes={new Map([[disk.id, disk]])}
      edges={edges}
      csrf="c"
      onUnauthorized={() => undefined}
    />,
  );
  fireEvent.click(screen.getByRole('button', { name: 'Review formatting as ext4' }));
  expect(await screen.findByRole('button', { name: 'Format as ext4' })).toBeTruthy();
  expect(calls[0]).toEqual({
    by_id: '/dev/disk/by-id/virtio-HCTESTA01-part1',
    identity_kind: 'serial',
    identity_value: 'HCTESTA01',
    filesystem: 'ext4',
    confirm: ['format'],
  });
});

it('formats as XFS when chosen, through review and apply', async () => {
  const calls: { url: string; body: Record<string, unknown> }[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit) => {
      calls.push({ url, body: JSON.parse(String(init.body)) as Record<string, unknown> });
      if (url.endsWith('/format/plan')) return json({ ...plan, step_up_required: false, filesystem: 'xfs' });
      return json({
        operation_id: 'op-2',
        action: 'format',
        outcome: 'succeeded',
        message: 'mkfs.xfs exited 0.',
      });
    }),
  );
  const blank = disk; // no filesystem_type: a blank disk
  render(
    <Ext4Format
      node={blank}
      nodes={new Map([[disk.id, blank]])}
      edges={[]}
      csrf="c"
      onUnauthorized={() => undefined}
    />,
  );
  fireEvent.change(screen.getByLabelText('Filesystem'), { target: { value: 'xfs' } });
  fireEvent.click(screen.getByRole('button', { name: 'Review formatting as XFS' }));
  const run = await screen.findByRole('button', { name: 'Format as XFS' });
  fireEvent.change(screen.getByLabelText(/Type the serial/), { target: { value: 'HCTESTA01' } });
  fireEvent.click(run);
  expect(await screen.findByText(/mkfs.xfs exited 0/)).toBeTruthy();
  expect(calls.map((c) => [c.url.replace(/^.*\/api\/v1/, ''), c.body.filesystem])).toEqual([
    ['/ext4/format/plan', 'xfs'],
    ['/ext4/format/apply', 'xfs'],
  ]);
});

it('offers only ext4 over an existing filesystem', () => {
  const signed: StorageNode = { ...disk, filesystem_type: 'ext4' };
  render(
    <Ext4Format
      node={signed}
      nodes={new Map([[disk.id, signed]])}
      edges={[]}
      csrf="c"
      onUnauthorized={() => undefined}
    />,
  );
  const opts = Array.from((screen.getByLabelText('Filesystem') as HTMLSelectElement).options);
  expect(opts.map((o) => [o.value, o.disabled])).toEqual([
    ['ext4', false],
    ['xfs', true],
    ['btrfs', true],
  ]);
  expect(screen.getByText(/XFS and Btrfs do not overwrite an existing filesystem/)).toBeTruthy();
});

it('does not offer to format a mounted partition', () => {
  render(
    <Ext4Format
      node={{ ...disk, mountpoint: '/srv/data' }}
      nodes={new Map()}
      edges={[]}
      csrf="c"
      onUnauthorized={() => undefined}
    />,
  );
  expect(screen.queryByRole('button')).toBeNull();
  expect(screen.getByText(/mounted at \/srv\/data/)).toBeTruthy();
});

it('withholds the write when the disk has no serial of its own to type', () => {
  const noSerial: StorageNode = {
    ...disk,
    persistent_id: 'wwn:naa.5000c500deadbe01',
    identifiers: [
      { kind: 'serial', value: 'CTRL01', source: 'nvme', scope: 'controller', ambiguous: false },
      { kind: 'by-id', value: 'wwn-0x5000c500deadbe01', source: 'probe', scope: 'device', ambiguous: false },
    ],
  };
  render(<PartitionWrite disk={noSerial} parts={parts} csrf="c" onUnauthorized={() => undefined} />);
  expect(screen.getByText(/does not report exactly one serial of its own/)).toBeTruthy();
  expect(screen.queryByRole('button', { name: 'Review writing this partition table' })).toBeNull();
  cleanup();
  render(
    <Ext4Format
      node={noSerial}
      nodes={new Map([[noSerial.id, noSerial]])}
      edges={[]}
      csrf="c"
      onUnauthorized={() => undefined}
    />,
  );
  expect(screen.getByText(/does not report exactly one serial of its own/)).toBeTruthy();
  expect(screen.queryByRole('button', { name: 'Review formatting as ext4' })).toBeNull();
});

it('forgets the typed serial and the sudo password on Cancel and on a new review', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => json(plan)),
  );
  render(<PartitionWrite disk={disk} parts={parts} csrf="c" onUnauthorized={() => undefined} />);
  fireEvent.click(screen.getByRole('button', { name: 'Review writing this partition table' }));
  await screen.findByText('Preview · nothing has been changed yet');
  fireEvent.change(screen.getByLabelText(/Type the serial/), { target: { value: 'HCTESTA01' } });
  fireEvent.change(screen.getByLabelText('Your sudo password'), { target: { value: 'secret' } });
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  fireEvent.click(screen.getByRole('button', { name: 'Review writing this partition table' }));
  await screen.findByText('Preview · nothing has been changed yet');
  expect((screen.getByLabelText(/Type the serial/) as HTMLInputElement).value).toBe('');
  expect((screen.getByLabelText('Your sudo password') as HTMLInputElement).value).toBe('');
  expect((screen.getByRole('button', { name: 'Write partition table' }) as HTMLButtonElement).disabled).toBe(
    true,
  );
});
