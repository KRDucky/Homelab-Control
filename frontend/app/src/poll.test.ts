// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
// SPDX-License-Identifier: GPL-3.0-or-later
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { pollWhileVisible } from './poll';

let visibility: DocumentVisibilityState = 'visible';
const setVisibility = (v: DocumentVisibilityState) => {
  visibility = v;
  document.dispatchEvent(new Event('visibilitychange'));
};

beforeEach(() => {
  vi.useFakeTimers();
  visibility = 'visible';
  vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility);
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it('polls only while visible, refreshes on return, and stops', () => {
  const run = vi.fn();
  const stop = pollWhileVisible(run, 1000);
  expect(run).not.toHaveBeenCalled();
  vi.advanceTimersByTime(2000);
  expect(run).toHaveBeenCalledTimes(2);
  setVisibility('hidden');
  vi.advanceTimersByTime(60_000);
  expect(run).toHaveBeenCalledTimes(2);
  setVisibility('visible');
  expect(run).toHaveBeenCalledTimes(3);
  vi.advanceTimersByTime(1000);
  expect(run).toHaveBeenCalledTimes(4);
  stop();
  vi.advanceTimersByTime(5000);
  setVisibility('visible');
  expect(run).toHaveBeenCalledTimes(4);
});
