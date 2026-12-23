// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import type { StorageNode } from '../storageModel';
import { suggestMountPath, validMountPath } from '../storageWrite';
import { MountPanel } from './StorageWrite';

const disk: StorageNode = {
  id: 'block:252:0',
  kind: 'block',
  name: 'vda',
  identity_status: 'observed',
  size_bytes: 2147483648,
  filesystem_type: 'ext4',
  identifiers: [
    { kind: 'serial', value: 'HCTESTA01', source: 'sysfs', scope: 'device', ambiguous: false },
    { kind: 'by-id', value: 'virtio-HCTESTA01', source: 'probe', scope: 'device', ambiguous: false },
  ],
  evidence: [{ source: 'test', confidence: 'observed' }],
};
const nodes = new Map([[disk.id, disk]]);
const fstabLine =
  'UUID=3f1c2a9e-4401-4b7a-8c3d-001122334455 /mnt/media ext4 defaults,nofail,x-systemd.device-timeout=10s,x-homelab-control 0 2';
const plan = {
  action: 'mount',
  risk: 'disruptive',
  step_up_required: true,
  confirmation_required: true,
  token: 'v1.token',
  expires_at: '2026-12-22T00:00:00Z',
  path: '/mnt/media',
  mount_unit: 'mnt-media.mount',
  fstab_line: fstabLine,
  effect: 'Mount this ext4 filesystem at /mnt/media now and at every boot.',
  consequences: ['The disk is not formatted or partitioned.'],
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

it('checks the mount point, reviews, and mounts after the sudo password only', async () => {
  const calls: { url: string; body: Record<string, unknown> }[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init: RequestInit) => {
      calls.push({ url, body: JSON.parse(String(init.body)) as Record<string, unknown> });
      if (url.endsWith('/mount/plan')) return json(plan);
      if (url.endsWith('/auth/step-up')) return json({ step_up_until: '2026-12-22T00:05:00Z' });
      return json({
        operation_id: 'op-1',
        action: 'mount',
        outcome: 'succeeded',
        message: '/mnt/media is mounted.',
      });
    }),
  );
  const onWritten = vi.fn();
  render(
    <MountPanel
      node={disk}
      nodes={nodes}
      edges={[]}
      csrf="c"
      onUnauthorized={() => undefined}
      onWritten={onWritten}
    />,
  );
  const input = screen.getByLabelText('Mount point');
  expect((input as HTMLInputElement).value).toBe('/mnt/disk-ctesta01');
  fireEvent.change(input, { target: { value: '/etc/x' } });
  expect(screen.queryByRole('button', { name: 'Review mounting' })).toBeNull();
  expect(screen.getByRole('alert').textContent).toContain('under /mnt or /srv');
  fireEvent.change(input, { target: { value: '/mnt/media' } });
  fireEvent.click(screen.getByRole('button', { name: 'Review mounting' }));
  expect(await screen.findByText(fstabLine)).toBeTruthy();
  expect(screen.queryByLabelText(/Type the serial/)).toBeNull();
  fireEvent.change(screen.getByLabelText('Your sudo password'), { target: { value: 'pw' } });
  fireEvent.click(screen.getByRole('button', { name: 'Mount' }));
  expect(await screen.findByText(/is mounted/)).toBeTruthy();
  expect(onWritten).toHaveBeenCalledTimes(1);
  const urls = calls.map((c) => c.url.replace(/^.*\/api\/v1/, ''));
  expect(urls).toEqual(['/storage/mount/plan', '/auth/step-up', '/storage/mount/apply']);
  expect(calls[0]?.body).toEqual({
    by_id: '/dev/disk/by-id/virtio-HCTESTA01',
    identity_kind: 'serial',
    identity_value: 'HCTESTA01',
    path: '/mnt/media',
    read_only: false,
    confirm: ['mount'],
  });
  expect(calls[2]?.body.token).toBe('v1.token');
  expect(JSON.stringify(calls[2]?.body)).not.toContain('pw');
});

it('offers unmount only for a mount under /mnt or /srv and shows the refusal', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () =>
      json(
        {
          error: 'forbidden',
          message:
            '/etc/fstab has a line for /mnt/media that Homelab Control did not write; it is not changed',
        },
        403,
      ),
    ),
  );
  render(
    <MountPanel
      node={{ ...disk, mountpoint: '/mnt/media' }}
      nodes={nodes}
      edges={[]}
      csrf="c"
      onUnauthorized={() => undefined}
    />,
  );
  fireEvent.click(screen.getByRole('button', { name: 'Review unmounting' }));
  expect((await screen.findByRole('alert')).textContent).toContain('did not write');
  cleanup();
  render(
    <MountPanel
      node={{ ...disk, mountpoint: '/home' }}
      nodes={nodes}
      edges={[]}
      csrf="c"
      onUnauthorized={() => undefined}
    />,
  );
  expect(screen.queryByRole('button', { name: 'Review unmounting' })).toBeNull();
  expect(screen.getByText(/not\s+managed here/)).toBeTruthy();
});

it('offers a mount for ext4, XFS and Btrfs, and nothing for other filesystems', () => {
  for (const fs of ['xfs', 'btrfs']) {
    render(
      <MountPanel
        node={{ ...disk, filesystem_type: fs }}
        nodes={nodes}
        edges={[]}
        csrf="c"
        onUnauthorized={() => undefined}
      />,
    );
    expect(screen.getByRole('button', { name: 'Review mounting' })).toBeTruthy();
    cleanup();
  }
  for (const fs of ['vfat', 'ntfs', 'swap']) {
    const { container } = render(
      <MountPanel
        node={{ ...disk, filesystem_type: fs }}
        nodes={nodes}
        edges={[]}
        csrf="c"
        onUnauthorized={() => undefined}
      />,
    );
    expect(container.textContent).toBe('');
    cleanup();
  }
});

it('uses the helper grammar for mount points', () => {
  for (const ok of ['/mnt/data', '/srv/media-disk_01', '/mnt/a/b/c']) expect(validMountPath(ok)).toBe(true);
  for (const bad of ['/mnt', '/mnt/', '/home/x', '/mnt/../etc', '/mnt/.x', '/mnt/a/b/c/d', '/mnt/a b'])
    expect(validMountPath(bad)).toBe(false);
  expect(suggestMountPath('WD-WX12AB34CD56')).toBe('/mnt/disk-ab34cd56');
  expect(suggestMountPath('')).toBe('/mnt/data');
});
