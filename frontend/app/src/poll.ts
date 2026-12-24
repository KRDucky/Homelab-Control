// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

/**
 * Calls run every ms while the browser tab is visible, and once as soon as a
 * hidden tab becomes visible again. A hidden tab makes no requests. Returns
 * the function that stops it.
 */
export function pollWhileVisible(run: () => void, ms: number): () => void {
  const tick = () => {
    if (document.visibilityState !== 'hidden') run();
  };
  const id = window.setInterval(tick, ms);
  document.addEventListener('visibilitychange', tick);
  return () => {
    window.clearInterval(id);
    document.removeEventListener('visibilitychange', tick);
  };
}
