<!-- SPDX-FileCopyrightText: 2027 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# Storage safety checklist · 2027-01-02

[Project handoff](README.md) · [Storage write helper design](../adr/0019-storage-write-helper.md)

## First priority — stale writes and LVM test coverage

At main `7705cfd8`, isolated tests reproduced a stale format request after an uncertain partition result and delayed authentication. Five of 48 cases failed. The LVM fixture missed five of six injected faults. Keep storage on hold.

The unpublished HC-STORAGE-7705 candidate is local Git tree `b5db87e105483190136207b2673dba3cc5f6b7c6`. Recover the local patch and compare its tree before relying on the results below. This docs branch contains no implementation patch.

- Reproduce the baseline with fake helpers. Delay authentication and renumber the device. Verify the same disk remains blocked while an unrelated disk still works.
- Repeat the 114 cases including 42 safety cases. Repeat 85 LVM stub checks, the healthy control and all six fault injections. The local candidate passed these checks and independent specialist review.
- Recheck the actual UI in a browser, installed packages in disposable guests and the [acceptance requirements](README.md#acceptance). The local safety pass covers only the tested scope.

## Separate mergerfs work

- The nine-file AppArmor and SnapRAID save branch was published at `9b3cac331bc0c3f1be9de81ac60d1f7ecd7cf5a7`. Revalidate against current main before opening a PR. Previous Debian 13.8 and Ubuntu 26.10 enforcement results covered the broader tree `4e7996df` only.
- Test exclusive directory locking, timeout with no writes, private backups, fresh saves, preservation of intervening edits and conditional fstab recovery. A failed flush can leave SnapRAID configuration replaced. The two files cannot be updated atomically together.
- Local tree `63047ec6` passed lexical branch alias checks. Cover duplicate branches, parity under a branch with a trailing dot component and paths below the mount point. Preserve sibling names and valid content placement. Symlink and bind-mount identity need separate evidence.
- Keep temporary mounts independent of SnapRAID. Preview both fstab and managed SnapRAID changes for persistence. Retain per-partition formatting consent and both permissions for combined GPT and format operations.
