// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { DriveSwap } from './pages/DriveSwap';
import type { StorageNode } from './storageModel';

const GiB = 1024 ** 3;
const node = (name: string, serial: string): StorageNode => ({
  id: `block:${name}`,
  kind: 'block',
  name,
  persistent_id: `serial:${serial}`,
  identifiers: [{ kind: 'serial', value: serial, source: 'sysfs', ambiguous: false }],
  identity_status: 'observed',
  size_bytes: 2 * GiB,
  evidence: [],
});
const old = node('vdb', 'OLD');
const mate = node('vdc', 'MATE');
const fresh = node('vdd', 'NEW');

function reply(body: unknown) {
  return Promise.resolve(
    new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }),
  );
}

/** A fake host: the test changes which disks are present and how far the resilver is. */
function host() {
  const world = {
    disks: [old, mate],
    resilver: 'running' as 'running' | 'done',
    applied: null as unknown,
    status: 'ok' as 'ok' | 'partial',
    storageFails: false,
  };
  const token = 'hcp1.abc.' + 'A'.repeat(43);
  const plan = { ok: true, executes: false, checks: [], steps: [], notes: [] };
  vi.stubGlobal(
    'fetch',
    vi.fn((path: string, init: RequestInit) => {
      const body = init.body ? JSON.parse(init.body as string) : null;
      if (path.endsWith('/replace/locate'))
        return reply({
          memberships: [{ technology: 'zfs', target: 'tank', member: 'vdb', state: 'FAULTED' }],
          notes: [],
        });
      if (path === '/api/v1/storage') {
        if (world.storageFails) return Promise.reject(new Error('network down'));
        return reply({
          collected_at: '',
          read_only: true,
          snapshot_persisted: false,
          graph: { nodes: world.disks, edges: [], claims: [], status: world.status, notes: [] },
        });
      }
      if (path.endsWith('/replace/plan')) return reply(plan);
      if (path.endsWith('/replace/review'))
        return reply({
          report: plan,
          commands: [['zpool', 'replace', 'tank', 'vdb', '/dev/disk/by-id/virtio-NEW']],
          risk: 'destructive',
          step_up_required: true,
          confirm_serial: true,
          token,
          consequences: [],
        });
      if (path.endsWith('/auth/step-up')) return reply({ step_up_until: '' });
      if (path.endsWith('/replace/apply')) {
        world.applied = body;
        return reply({
          operation_id: 'op-1',
          outcome: 'succeeded',
          message: 'The replacement started.',
          steps: [],
        });
      }
      if (path === '/api/v1/zfs')
        return reply({
          status: {
            available: true,
            report: {
              datasets: [],
              pools: [
                world.resilver === 'running'
                  ? {
                      name: 'tank',
                      health: 'DEGRADED',
                      scan: 'resilver in progress, 40.5% done',
                      vdevs: [{ name: 'replacing-0', depth: 2, state: 'DEGRADED' }],
                    }
                  : {
                      name: 'tank',
                      health: 'ONLINE',
                      scan: 'resilvered 1G',
                      vdevs: [{ name: 'virtio-NEW', depth: 2 }],
                    },
              ],
            },
          },
        });
      return Promise.reject(new Error(`unexpected ${path}`));
    }),
  );
  return world;
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  localStorage.clear();
});

const swap = () => (
  <DriveSwap
    old={old}
    csrf="c"
    canRun
    bay="Front · 3"
    onUnauthorized={() => {}}
    pollMs={60000}
    rebuildPollMs={60000}
  />
);

describe('guided drive swap', () => {
  it('says when to insert, waits for the rebuild, then says when to remove the old drive', async () => {
    const world = host();
    render(swap());
    fireEvent.click(screen.getByRole('button', { name: 'Start the guided swap' }));

    // 1. Insert: nothing new yet; the old drive must stay.
    expect(await screen.findByText(/Insert the new drive now/)).toBeTruthy();
    expect(await screen.findByText(/Waiting for a new drive to appear/)).toBeTruthy();
    world.disks = [old, mate, fresh];
    fireEvent.click(screen.getByRole('button', { name: 'Check now' }));
    fireEvent.click(await screen.findByLabelText(/NEW/));
    const use = screen.getByRole('button', { name: 'Use this drive' }) as HTMLButtonElement;
    expect(use.disabled).toBe(true);
    fireEvent.click(screen.getByLabelText(/serial printed on the label of the drive I inserted is/));
    fireEvent.click(use);

    // 2. Review and run, with the new drive named by its persistent identity.
    fireEvent.click(await screen.findByRole('button', { name: 'Review running this replacement' }));
    fireEvent.change(await screen.findByLabelText(/serial printed on the new disk/), {
      target: { value: 'NEW' },
    });
    fireEvent.change(screen.getByLabelText('Your sudo password'), { target: { value: 'pw' } });
    fireEvent.click(screen.getByRole('button', { name: 'Run replacement' }));
    expect(await screen.findByText(/Do not remove any drive yet/)).toBeTruthy();
    expect(world.applied).toMatchObject({
      technology: 'zfs',
      target: 'tank',
      member: 'vdb',
      new: 'serial:NEW',
    });

    // 3. Rebuild: no way on while the resilver runs.
    expect(await screen.findByText(/40.5% done/)).toBeTruthy();
    expect(screen.queryByRole('button', { name: /continue/ })).toBeNull();
    world.resilver = 'done';
    fireEvent.click(screen.getByRole('button', { name: 'Check now' }));
    fireEvent.click(await screen.findByRole('button', { name: 'The rebuild has finished: continue' }));

    // 4. Remove: names the old drive and its bay; pulling the wrong one is caught.
    expect(await screen.findByText(/Remove the old drive now/)).toBeTruthy();
    expect(screen.getByText(/bay Front · 3/)).toBeTruthy();
    world.disks = [old, fresh];
    fireEvent.click(screen.getByRole('button', { name: 'Check now' }));
    expect((await screen.findByRole('alert')).textContent).toMatch(/MATE/);
    world.disks = [mate, fresh];
    fireEvent.click(screen.getByRole('button', { name: 'Check now' }));

    // 5. Done once the old drive is gone.
    expect(await screen.findByText(/Done\. The old drive/)).toBeTruthy();
  });

  it('stops the user when the old drive is pulled before the rebuild', async () => {
    const world = host();
    render(swap());
    fireEvent.click(screen.getByRole('button', { name: 'Start the guided swap' }));
    expect(await screen.findByText(/Insert the new drive now/)).toBeTruthy();
    world.disks = [mate];
    fireEvent.click(await screen.findByRole('button', { name: 'Check now' }));
    expect((await screen.findByRole('alert')).textContent).toMatch(
      /old drive OLD is no longer present. Put it back/,
    );
  });

  // HC-016 (owner 2026-12-21): a drive that disappears is named by its label
  // serial, also when it is keyed by WWN.
  it('names a disappeared WWN-keyed drive by its label serial', async () => {
    const world = host();
    const wwnMate = { ...mate, persistent_id: 'wwn:naa.5000cca252c8d2a1' };
    world.disks = [old, wwnMate];
    render(swap());
    fireEvent.click(screen.getByRole('button', { name: 'Start the guided swap' }));
    expect(await screen.findByText(/Insert the new drive now/)).toBeTruthy();
    world.disks = [old];
    fireEvent.click(await screen.findByRole('button', { name: 'Check now' }));
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toMatch(/disappeared \(MATE\)/);
    expect(alert.textContent).not.toMatch(/naa\./);
  });

  it('resumes the rebuild step after the page is reopened', async () => {
    host();
    localStorage.setItem(
      'hc.driveSwap.serial:OLD',
      JSON.stringify({
        phase: 'rebuild',
        membership: { technology: 'zfs', target: 'tank', member: 'vdb' },
        baseline: ['serial:OLD', 'serial:MATE'],
        newId: 'serial:NEW',
        newSerial: 'NEW',
      }),
    );
    render(swap());
    expect(await screen.findByText(/40.5% done/)).toBeTruthy();
  });

  // Codex review of #232, finding 3 (and second pass): pulling an NVMe drive
  // disconnects every namespace of its controller. No removal instruction
  // while another namespace is present, however the drive is labelled, while
  // the inventory is incomplete, or after a refresh failed.
  const ns = (name: string, uuid: string, ambiguous = false): StorageNode => ({
    id: `block:${name}`,
    kind: 'block',
    name,
    persistent_id: `nvme-uuid:uuid.${uuid}`,
    identifiers: [{ kind: 'controller-serial', value: 'S6CTRL01', source: 'sysfs', ambiguous }],
    identity_status: 'observed',
    size_bytes: 2 * GiB,
    evidence: [],
  });
  const removeAt = (o: StorageNode, others: StorageNode[]) => {
    localStorage.setItem(
      `hc.driveSwap.${o.persistent_id}`,
      JSON.stringify({
        phase: 'remove',
        membership: { technology: 'zfs', target: 'tank', member: 'vdb' },
        baseline: [o.persistent_id, ...others.map((n) => n.persistent_id), 'serial:MATE'],
        newId: 'serial:NEW',
        newSerial: 'NEW',
      }),
    );
    render(
      <DriveSwap old={o} csrf="c" canRun onUnauthorized={() => {}} pollMs={60000} rebuildPollMs={60000} />,
    );
  };

  for (const ambiguous of [false, true]) {
    it(`does not say to remove a drive whose controller still has other namespaces (serial ambiguous: ${ambiguous})`, async () => {
      const nvmeOld = ns('nvme1n1', '12345678-1234-1234-1234-123456789001', ambiguous);
      const sibling = ns('nvme1n2', '12345678-1234-1234-1234-123456789002', ambiguous);
      const world = host();
      world.disks = [nvmeOld, sibling, mate, fresh];
      removeAt(nvmeOld, [sibling]);
      const alert = await screen.findByRole('alert');
      expect(alert.textContent).toMatch(/Do not remove the drive yet/);
      expect(alert.textContent).toMatch(/nvme1n2/);
      expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
      world.disks = [nvmeOld, mate, fresh];
      fireEvent.click(screen.getByRole('button', { name: 'Check now' }));
      expect(await screen.findByText(/Remove the old drive now/)).toBeTruthy();
    });
  }

  it('does not say to remove an NVMe drive while the inventory is incomplete', async () => {
    const nvmeOld = ns('nvme1n1', '12345678-1234-1234-1234-123456789001');
    const world = host();
    world.disks = [nvmeOld, mate, fresh];
    world.status = 'partial';
    removeAt(nvmeOld, []);
    const alert = await screen.findByRole('alert');
    expect(alert.textContent).toMatch(/inventory is incomplete/);
    expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
  });

  it('withdraws the removal instruction when a refresh fails', async () => {
    const nvmeOld = ns('nvme1n1', '12345678-1234-1234-1234-123456789001');
    const world = host();
    world.disks = [nvmeOld, mate, fresh];
    removeAt(nvmeOld, []);
    expect(await screen.findByText(/Remove the old drive now/)).toBeTruthy();
    world.storageFails = true;
    fireEvent.click(screen.getByRole('button', { name: 'Check now' }));
    expect(await screen.findByText(/Checking whether the drive holds other namespaces/)).toBeTruthy();
    expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
  });

  const setVisibility = (v: DocumentVisibilityState) => {
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue(v);
    fireEvent(document, new Event('visibilitychange'));
  };

  // Codex review of the hidden-tab change: nothing checked before the tab was
  // hidden may tell the person to pull a drive when they come back.
  it('withdraws the removal instruction while the tab is hidden and checks again on return', async () => {
    const nvmeOld = ns('nvme1n1', '12345678-1234-1234-1234-123456789001');
    const sibling = ns('nvme1n2', '12345678-1234-1234-1234-123456789002');
    const world = host();
    world.disks = [nvmeOld, mate, fresh];
    removeAt(nvmeOld, []);
    try {
      expect(await screen.findByText(/Remove the old drive now/)).toBeTruthy();
      fireEvent.click(screen.getByRole('button', { name: 'Check now' })); // answers after the tab is hidden
      setVisibility('hidden');
      expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
      await new Promise((r) => setTimeout(r, 20));
      expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
      world.disks = [nvmeOld, sibling, mate, fresh];
      setVisibility('visible');
      expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
      expect((await screen.findByRole('alert')).textContent).toMatch(/nvme1n2/);
    } finally {
      vi.restoreAllMocks();
    }
  });

  // Graphify review of #250: SATA and SAS drives too, not only NVMe.
  it('says to remove a SATA drive only while a current inventory is shown', async () => {
    const world = host();
    world.disks = [old, mate, fresh];
    removeAt(old, []);
    try {
      expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
      expect(await screen.findByText(/Remove the old drive now/)).toBeTruthy();
      setVisibility('hidden');
      expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
      setVisibility('visible');
      expect(await screen.findByText(/Remove the old drive now/)).toBeTruthy();
      world.storageFails = true;
      fireEvent.click(screen.getByRole('button', { name: 'Check now' }));
      expect(
        await screen.findByText(/Checking the storage inventory before you remove the drive/),
      ).toBeTruthy();
      expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
    } finally {
      vi.restoreAllMocks();
    }
  });

  it('checks a finished rebuild again after the tab was hidden', async () => {
    const world = host();
    localStorage.setItem(
      'hc.driveSwap.serial:OLD',
      JSON.stringify({
        phase: 'rebuild',
        membership: { technology: 'zfs', target: 'tank', member: 'vdb' },
        baseline: ['serial:OLD', 'serial:MATE'],
        newId: 'serial:NEW',
        newSerial: 'NEW',
      }),
    );
    world.resilver = 'done';
    render(swap());
    try {
      expect(await screen.findByRole('button', { name: /rebuild has finished/ })).toBeTruthy();
      setVisibility('hidden');
      expect(screen.queryByRole('button', { name: /rebuild has finished/ })).toBeNull();
      setVisibility('visible');
      expect(await screen.findByRole('button', { name: /rebuild has finished/ })).toBeTruthy();
    } finally {
      vi.restoreAllMocks();
    }
  });

  it('does not take a drive missing from an incomplete inventory as removed', async () => {
    const world = host();
    world.disks = [mate, fresh];
    world.status = 'partial';
    removeAt(old, []);
    expect(await screen.findByText(/cannot confirm that it was removed/)).toBeTruthy();
    expect(screen.queryByText(/Done\. The old drive/)).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'I have removed it: finish' }));
    expect(await screen.findByText(/Done\. The old drive/)).toBeTruthy();
  });

  it('does not check in a tab that is already hidden', async () => {
    const nvmeOld = ns('nvme1n1', '12345678-1234-1234-1234-123456789001');
    const world = host();
    world.disks = [nvmeOld, mate, fresh];
    try {
      setVisibility('hidden');
      removeAt(nvmeOld, []);
      await new Promise((r) => setTimeout(r, 20));
      expect(vi.mocked(fetch)).not.toHaveBeenCalled();
      expect(screen.queryByText(/Remove the old drive now/)).toBeNull();
      setVisibility('visible');
      expect(await screen.findByText(/Remove the old drive now/)).toBeTruthy();
    } finally {
      vi.restoreAllMocks();
    }
  });

  it('ignores a check that began before the tab was hidden and fails after the return', async () => {
    const nvmeOld = ns('nvme1n1', '12345678-1234-1234-1234-123456789001');
    const world = host();
    world.disks = [nvmeOld, mate, fresh];
    removeAt(nvmeOld, []);
    try {
      expect(await screen.findByText(/Remove the old drive now/)).toBeTruthy();
      let fail: (e: Error) => void = () => {};
      vi.mocked(fetch).mockImplementationOnce(() => new Promise((_, reject) => (fail = reject)));
      fireEvent.click(screen.getByRole('button', { name: 'Check now' }));
      setVisibility('hidden');
      setVisibility('visible');
      expect(await screen.findByText(/Remove the old drive now/)).toBeTruthy();
      fail(new Error('late failure'));
      await new Promise((r) => setTimeout(r, 20));
      expect(screen.getByText(/Remove the old drive now/)).toBeTruthy();
      expect(screen.queryByText(/late failure/)).toBeNull();
    } finally {
      vi.restoreAllMocks();
    }
  });
});
