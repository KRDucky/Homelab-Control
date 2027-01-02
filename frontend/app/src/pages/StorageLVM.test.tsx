// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import type { StorageEdge, StorageNode } from '../storageModel';
import { lvmCandidates, lvmCountProblem, validLVMName } from '../storageWrite';
import { Ext4Format, LVMCreate, MountPanel } from './StorageWrite';

function disk(i: number, extra: Partial<StorageNode> = {}): StorageNode {
  const serial = `HCLVM0${i}`;
  return {
    id: `block:252:${i * 16}`,
    kind: 'block',
    name: `vd${'abcdefgh'[i]}`,
    identity_status: 'observed',
    size_bytes: 2147483648,
    identifiers: [
      { kind: 'serial', value: serial, source: 'sysfs', scope: 'device', ambiguous: false },
      { kind: 'by-id', value: `virtio-${serial}`, source: 'probe', scope: 'device', ambiguous: false },
    ],
    evidence: [{ source: 'test', confidence: 'observed' }],
    ...extra,
  };
}

const disks = [1, 2, 3, 4, 5, 6].map((i) => disk(i));
const plan = {
  action: 'create',
  risk: 'destructive',
  step_up_required: true,
  confirmation_required: true,
  token: 'v1.token',
  expires_at: '2026-12-22T00:00:00Z',
  usable_bytes: 1530 * 4194304,
  cache_bytes: 511 * 4194304,
  effect: 'Erase 5 disks and create volume group tank2 with one raid6 logical volume media.',
  consequences: ['Everything on every listed disk is erased.'],
  warnings: null,
};

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

afterEach(() => {
  cleanup();
  window.sessionStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it('offers only blank whole disks named by an accepted by-id path', () => {
  const edges: StorageEdge[] = [
    {
      from: 'block:252:16',
      to: 'part:1',
      kind: 'contains',
      evidence: { source: 't', confidence: 'observed' },
    },
  ];
  const nodes = [
    ...disks,
    disk(7, { filesystem_type: 'ext4' }),
    disk(0, { mountpoint: '/srv' }),
    { ...disk(3), id: 'block:9:9', identifiers: [] },
  ];
  const ids = lvmCandidates(nodes, edges).map((c) => c.serial);
  expect(ids).toEqual(['HCLVM02', 'HCLVM03', 'HCLVM04', 'HCLVM05', 'HCLVM06']);
  expect(lvmCandidates(nodes, edges)[0]?.target.by_id).toBe('/dev/disk/by-id/virtio-HCLVM02');
});

it('checks names and disk counts like the helper', () => {
  for (const good of ['tank2', 'mycache', 'backupsnapshot']) expect(validLVMName(good)).toBe(true);
  for (const bad of ['', 'Tank', '1vg', 'a-b', 'x_rmeta', 'x_vdata', 'snapshot', 'pvmove1', 'a'.repeat(32)]) {
    expect(validLVMName(bad)).toBe(false);
  }
  expect(lvmCountProblem('raid6', 4)).toMatch(/at least 5/);
  expect(lvmCountProblem('raid6', 5)).toBeNull();
  expect(lvmCountProblem('raid10', 5)).toMatch(/even/);
  expect(lvmCountProblem('raid1', 2)).toBeNull();
  expect(lvmCountProblem('raid5', 17)).toMatch(/16/);
});

it('reviews a RAID6 group with an SSD cache and creates it after the group name and sudo password', async () => {
  const calls: { url: string; body: Record<string, unknown> }[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit) => {
      calls.push({ url, body: JSON.parse(String(init.body)) as Record<string, unknown> });
      if (url.endsWith('/lvm/create/plan')) return json(plan);
      if (url.endsWith('/auth/step-up')) return json({ step_up_until: '2026-12-22T00:05:00Z' });
      return json({ operation_id: 'op-1', action: 'create', outcome: 'succeeded', message: 'Created.' });
    }),
  );
  const onWritten = vi.fn();
  render(
    <LVMCreate nodes={disks} edges={[]} csrf="c" onUnauthorized={() => undefined} onWritten={onWritten} />,
  );
  for (const s of ['HCLVM01', 'HCLVM02', 'HCLVM03', 'HCLVM04']) fireEvent.click(screen.getByText(s));
  expect(screen.getByText(/raid6 needs at least 5 disks; 4 chosen/)).toBeTruthy();
  expect(screen.queryByText('Review creating this volume group')).toBeNull();
  fireEvent.click(screen.getByText('HCLVM05'));
  fireEvent.change(screen.getByLabelText('Volume group name'), { target: { value: 'tank2' } });
  fireEvent.change(screen.getByLabelText('Volume name'), { target: { value: 'media' } });
  fireEvent.change(screen.getByLabelText('SSD cache (optional)'), { target: { value: 'block:252:96' } });
  fireEvent.click(screen.getByText('Review creating this volume group'));
  await screen.findByText(/Usable size: 6.0 GiB · cache 2.0 GiB/);
  expect(calls[0]?.body).toMatchObject({
    vg: 'tank2',
    lv: 'media',
    profile: 'raid6',
    writeback: false,
    confirm: ['format'],
    cache: { by_id: '/dev/disk/by-id/virtio-HCLVM06', identity_kind: 'serial', identity_value: 'HCLVM06' },
  });
  expect((calls[0]?.body.disks as unknown[]).length).toBe(5);
  const run = screen.getByText('Erase 6 disks and create') as HTMLButtonElement;
  fireEvent.change(screen.getByLabelText('Your sudo password'), { target: { value: 'pw' } });
  expect(run.disabled).toBe(true);
  // Every erased disk's label serial is typed (ADR 0019 C-3-1); one wrong keeps it disabled.
  for (let i = 1; i <= 6; i++) {
    fireEvent.change(screen.getByLabelText(`Serial of disk ${i} (HCLVM0${i})`), {
      target: { value: i === 3 ? 'HCLVM04' : `HCLVM0${i}` },
    });
  }
  expect(run.disabled).toBe(true);
  fireEvent.change(screen.getByLabelText('Serial of disk 3 (HCLVM03)'), { target: { value: ' HCLVM03 ' } });
  expect(run.disabled).toBe(false);
  fireEvent.click(run);
  await screen.findByText(/Done\. Created\./);
  expect(calls.map((c) => c.url.replace(/^.*\/api\/v1/, ''))).toEqual([
    '/storage/lvm/create/plan',
    '/auth/step-up',
    '/storage/lvm/create/apply',
  ]);
  expect(calls[2]?.body).toMatchObject({ token: 'v1.token', confirm: ['format'] });
  expect(onWritten).toHaveBeenCalled();
});

it('asks for the writeback confirmation only with a cache and writeback chosen', async () => {
  const calls: Record<string, unknown>[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (_url: string, init: RequestInit) => {
      calls.push(JSON.parse(String(init.body)) as Record<string, unknown>);
      return json(plan);
    }),
  );
  render(<LVMCreate nodes={disks} edges={[]} csrf="c" onUnauthorized={() => undefined} />);
  for (const s of ['HCLVM01', 'HCLVM02']) fireEvent.click(screen.getByText(s));
  fireEvent.change(screen.getByLabelText('RAID type'), { target: { value: 'raid1' } });
  expect(screen.queryByLabelText(/Writeback/)).toBeNull();
  fireEvent.change(screen.getByLabelText('SSD cache (optional)'), { target: { value: 'block:252:48' } });
  fireEvent.click(screen.getByLabelText(/Writeback/));
  fireEvent.click(screen.getByText('Review creating this volume group'));
  await screen.findByText(/Usable size/);
  expect(calls[0]).toMatchObject({ profile: 'raid1', writeback: true, confirm: ['format', 'lvm-writeback'] });
});

it('says why it is not offered with fewer than two blank disks', () => {
  render(
    <LVMCreate nodes={[disks[0] as StorageNode]} edges={[]} csrf="c" onUnauthorized={() => undefined} />,
  );
  expect(screen.getByText(/needs at least two blank whole disks/)).toBeTruthy();
});

it('forgets a cache SSD that went away, with its writeback choice', () => {
  const props = { edges: [], csrf: 't', onUnauthorized: () => {}, onWritten: () => undefined };
  const { rerender } = render(<LVMCreate nodes={disks} {...props} />);
  const select = () => screen.getByLabelText<HTMLSelectElement>('SSD cache (optional)');
  fireEvent.change(select(), { target: { value: 'block:252:96' } });
  fireEvent.click(screen.getByRole('checkbox', { name: /Writeback/ }));
  rerender(<LVMCreate nodes={disks.slice(0, 5)} {...props} />);
  rerender(<LVMCreate nodes={disks} {...props} />);
  expect(select().value).toBe('');
  fireEvent.change(select(), { target: { value: 'block:252:96' } });
  expect(screen.getByRole<HTMLInputElement>('checkbox', { name: /Writeback/ }).checked).toBe(false);
});

it('blocks every named disk, in every write form, after a lost LVM answer', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) => {
      if (url.endsWith('/lvm/create/plan')) return json({ ...plan, step_up_required: false });
      return Promise.reject(new TypeError('network down'));
    }),
  );
  const common = { edges: [], csrf: 'c', onUnauthorized: () => undefined };
  render(<LVMCreate nodes={disks} {...common} />);
  for (const s of ['HCLVM01', 'HCLVM02']) fireEvent.click(screen.getByText(s));
  fireEvent.change(screen.getByLabelText('RAID type'), { target: { value: 'raid1' } });
  fireEvent.change(screen.getByLabelText('SSD cache (optional)'), { target: { value: 'block:252:48' } });
  fireEvent.click(screen.getByText('Review creating this volume group'));
  for (let i = 1; i <= 3; i++) {
    fireEvent.change(await screen.findByLabelText(`Serial of disk ${i} (HCLVM0${i})`), {
      target: { value: `HCLVM0${i}` },
    });
  }
  fireEvent.click(screen.getByText('Erase 3 disks and create'));
  expect((await screen.findByRole('alert')).textContent).toMatch(/no answer came back.*Check the disks/);
  cleanup();
  const at = (i: number, extra: Partial<StorageNode> = {}) => {
    const n = disk(i, extra);
    return { node: n, nodes: new Map([[n.id, n]]) };
  };
  for (const i of [1, 2, 3]) {
    render(<Ext4Format {...at(i)} {...common} />);
    expect(screen.queryByRole('button', { name: 'Review formatting as ext4' })).toBeNull();
    cleanup();
  }
  render(<MountPanel {...at(1, { filesystem_type: 'ext4' })} {...common} />);
  expect(screen.queryByRole('button', { name: 'Review mounting' })).toBeNull();
  cleanup();
  render(<MountPanel {...at(1, { mountpoint: '/mnt/a' })} {...common} />);
  expect(screen.queryByRole('button', { name: 'Review unmounting' })).toBeNull();
  cleanup();
  render(<Ext4Format {...at(4)} {...common} />);
  expect(screen.getByRole('button', { name: 'Review formatting as ext4' })).toBeTruthy();
  cleanup();
  // Confirming in the LVM form releases every disk it named.
  render(<LVMCreate nodes={disks} {...common} />);
  for (const s of ['HCLVM01', 'HCLVM02']) fireEvent.click(screen.getByText(s));
  fireEvent.change(screen.getByLabelText('RAID type'), { target: { value: 'raid1' } });
  fireEvent.change(screen.getByLabelText('SSD cache (optional)'), { target: { value: 'block:252:48' } });
  fireEvent.click(screen.getByRole('button', { name: 'I have checked the disks' }));
  expect(screen.getByText('Review creating this volume group')).toBeTruthy();
  expect(window.sessionStorage.length).toBe(0);
});
