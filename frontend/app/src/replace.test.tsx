// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { ReplacePlan } from './pages/ReplacePlan';
import type { StorageNode } from './storageModel';

const disk: StorageNode = {
  id: 'disk:vdx',
  kind: 'disk',
  name: 'vdx',
  identity_status: 'observed',
  persistent_id: 'serial:NEW1',
  size_bytes: 21474836480,
  identifiers: [{ kind: 'by-id', value: 'virtio-NEW1', source: '/dev/disk/by-id', ambiguous: false }],
  evidence: [],
};

function reply(body: unknown) {
  return Promise.resolve(
    new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } }),
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('drive replacement plan', () => {
  it('posts the selected disk as the replacement and shows checks and commands', async () => {
    const fetchMock = vi.fn(() =>
      reply({
        ok: true,
        executes: false,
        checks: [
          {
            id: 'redundancy',
            status: 'pass',
            detail: 'mirror-0 (ONLINE) can rebuild vdb from its other devices',
          },
        ],
        steps: [
          {
            kind: 'physical',
            text: 'Find the disk with serial OLD by its label.',
            destructive: false,
            executable: false,
          },
          {
            kind: 'command',
            text: 'Replace the device.',
            command: ['zpool', 'replace', 'tank', 'vdb', '/dev/disk/by-id/virtio-NEW1'],
            destructive: true,
            executable: false,
          },
        ],
        old: { node: 'vdb', serial: 'OLD' },
        new: { node: 'vdx', serial: 'NEW1', by_id: 'virtio-NEW1' },
        notes: ['This is a plan. Nothing was run.'],
      }),
    );
    vi.stubGlobal('fetch', fetchMock);
    render(<ReplacePlan disk={disk} csrf="c" onUnauthorized={() => {}} />);
    fireEvent.change(screen.getByLabelText('Pool name'), { target: { value: 'tank' } });
    fireEvent.change(screen.getByLabelText('Device as zpool status names it'), { target: { value: 'vdb' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check plan' }));
    await waitFor(() => expect(fetchMock).toHaveBeenCalled());
    const [path, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit];
    expect(path).toBe('/api/v1/storage/replace/plan');
    expect(JSON.parse(init.body as string)).toEqual({
      technology: 'zfs',
      target: 'tank',
      member: 'vdb',
      new: 'virtio-NEW1',
    });
    expect(await screen.findByText('zpool replace tank vdb /dev/disk/by-id/virtio-NEW1')).toBeTruthy();
    expect(screen.getByText(/The checks pass/)).toBeTruthy();
    expect(screen.getByText('OLD')).toBeTruthy();
    // The only button checks a plan; nothing here runs a command.
    expect(screen.getAllByRole('button').map((b) => b.textContent)).toEqual(['Check plan']);
  });

  it('hides the steps of a refused plan', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() =>
        reply({
          ok: false,
          executes: false,
          checks: [{ id: 'new-unused', status: 'fail', detail: 'virtio-NEW1 is not blank (contains)' }],
          steps: [
            {
              kind: 'command',
              text: 'Replace.',
              command: ['zpool', 'replace'],
              destructive: true,
              executable: false,
            },
          ],
          notes: [],
        }),
      ),
    );
    render(<ReplacePlan disk={disk} csrf="c" onUnauthorized={() => {}} />);
    fireEvent.change(screen.getByLabelText('Pool name'), { target: { value: 'tank' } });
    fireEvent.change(screen.getByLabelText('Device as zpool status names it'), { target: { value: 'vdb' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check plan' }));
    expect(await screen.findByText(/The plan is refused/)).toBeTruthy();
    expect(screen.queryByRole('list', { name: 'Replacement steps' })).toBeNull();
  });

  it('refuses a disk without a by-id name', () => {
    render(<ReplacePlan disk={{ ...disk, identifiers: [] }} csrf="c" onUnauthorized={() => {}} />);
    expect(screen.getByText(/no \/dev\/disk\/by-id name/)).toBeTruthy();
  });

  it('reviews and runs the plan only with storage.replace, the typed serial and the password', async () => {
    const plan = {
      ok: true,
      executes: false,
      checks: [],
      steps: [],
      new: { node: 'vdx', serial: 'NEW1', by_id: 'virtio-NEW1' },
      notes: [],
    };
    const token = 'hcp1.abc.' + 'A'.repeat(43);
    const calls: [string, unknown][] = [];
    const fetchMock = vi.fn((path: string, init: RequestInit) => {
      calls.push([path, init.body ? JSON.parse(init.body as string) : null]);
      if (path.endsWith('/replace/plan')) return reply(plan);
      if (path.endsWith('/replace/review'))
        return reply({
          report: plan,
          commands: [['zpool', 'replace', 'tank', 'vdb', '/dev/disk/by-id/virtio-NEW1']],
          risk: 'destructive',
          step_up_required: true,
          confirm_serial: true,
          token,
          consequences: ['The new disk is overwritten.'],
        });
      if (path.endsWith('/auth/step-up')) return reply({ step_up_until: '2026-12-01T00:00:00Z' });
      return reply({
        operation_id: 'op-1',
        outcome: 'succeeded',
        message: 'The replacement started.',
        steps: [{ argv: ['zpool', 'replace'], exit_code: 0 }],
      });
    });
    vi.stubGlobal('fetch', fetchMock);
    render(<ReplacePlan disk={disk} csrf="c" onUnauthorized={() => {}} canRun />);
    fireEvent.change(screen.getByLabelText('Pool name'), { target: { value: 'tank' } });
    fireEvent.change(screen.getByLabelText('Device as zpool status names it'), { target: { value: 'vdb' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check plan' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Review running this replacement' }));
    expect(await screen.findByText('zpool replace tank vdb /dev/disk/by-id/virtio-NEW1')).toBeTruthy();
    const run = screen.getByRole('button', { name: 'Run replacement' }) as HTMLButtonElement;
    expect(run.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText(/serial printed on the new disk/), { target: { value: 'NEW1' } });
    fireEvent.change(screen.getByLabelText('Your sudo password'), { target: { value: 'pw' } });
    fireEvent.click(run);
    expect(await screen.findByText(/The replacement started/)).toBeTruthy();
    expect(calls.map((c) => c[0])).toEqual([
      '/api/v1/storage/replace/plan',
      '/api/v1/storage/replace/review',
      '/api/v1/auth/step-up',
      '/api/v1/storage/replace/apply',
    ]);
    expect(calls[3]?.[1]).toEqual({
      technology: 'zfs',
      target: 'tank',
      member: 'vdb',
      new: 'virtio-NEW1',
      token,
      confirm_serial: 'NEW1',
    });
  });

  it('does not offer to run without storage.replace', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => reply({ ok: true, executes: false, checks: [], steps: [], notes: [] })),
    );
    render(<ReplacePlan disk={disk} csrf="c" onUnauthorized={() => {}} />);
    fireEvent.change(screen.getByLabelText('Pool name'), { target: { value: 'tank' } });
    fireEvent.change(screen.getByLabelText('Device as zpool status names it'), { target: { value: 'vdb' } });
    fireEvent.click(screen.getByRole('button', { name: 'Check plan' }));
    expect(await screen.findByText(/The checks pass/)).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Review running this replacement' })).toBeNull();
  });
});
