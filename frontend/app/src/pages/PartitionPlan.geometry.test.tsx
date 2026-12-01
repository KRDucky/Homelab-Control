// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { afterEach, expect, it } from 'vitest';
import { cleanup, render, screen } from '@testing-library/react';
import { PartitionPlan } from './PartitionPlan';
import type { StorageEdge, StorageNode } from '../storageModel';

const evidence: StorageNode['evidence'] = [{ source: 'test', confidence: 'observed' }];

function mount(diskSize: number, start?: number, size?: number) {
  const disk: StorageNode = {
    id: 'disk',
    kind: 'disk',
    name: 'sda',
    identity_status: 'observed',
    size_bytes: diskSize,
    evidence,
  };
  const part: StorageNode = {
    id: 'part',
    kind: 'partition',
    name: 'sda1',
    identity_status: 'observed',
    ...(start === undefined ? {} : { start_bytes: start }),
    ...(size === undefined ? {} : { size_bytes: size }),
    evidence,
  };
  const edges: StorageEdge[] = [
    { from: disk.id, to: part.id, kind: 'contains', evidence: { source: 'test', confidence: 'observed' } },
  ];
  render(
    <PartitionPlan
      disk={disk}
      nodes={new Map([[part.id, part]])}
      edges={edges}
      csrf="test"
      onUnauthorized={() => undefined}
    />,
  );
}

afterEach(cleanup);

it.each([
  [0, 1, 1],
  [1000, undefined, 1],
  [1000, 1, undefined],
  [1000, -1, 1],
  [1000, 1, 0],
])('does not draw unavailable or invalid geometry (%s, %s, %s)', (diskSize, start, size) => {
  if (diskSize === undefined) throw new Error('missing disk fixture size');
  mount(diskSize, start, size);
  expect(screen.queryByRole('img', { name: /Partition layout/ })).toBeNull();
  expect(screen.getByText('sda1')).toBeTruthy();
});

it('marks a tiny observed partition without changing its SVG width', () => {
  mount(1000000, 1000, 1);
  const bar = screen.getByRole('img', { name: /Partition layout/ });
  const rect = bar.querySelector('rect');
  expect(rect?.getAttribute('width')).toBe('0.001');
  expect(rect?.classList.contains('partition-tiny')).toBe(true);
  expect(bar.querySelectorAll('[style]')).toHaveLength(0);
  expect(screen.getByText('sda1')).toBeTruthy();
});
