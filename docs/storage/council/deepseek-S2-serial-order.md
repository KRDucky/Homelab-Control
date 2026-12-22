# DeepSeek read-only check: serial-null vs refused ordering (S2-serial-order)

- **Agent:** ANALYST / DeepSeek (task S2-serial-order)
- **Checked commit:** `98018c0ec2ab63ce0795e2b3c23bcb306c03f516` on `origin/feat/storage-c31-pin`
- **Question:** does the missing-serial message hide a more specific refusal (e.g. `target.refused`)
  when `confirmSerial` returns null, in `PartitionWrite` and in `Ext4Format`?

Terminology used below, consistent with the prior S2 checks: a described behavior is
**closed** when it is present in the code at that commit, and **open** when it is not present.
The `confirmSerial` rule itself (withhold the write unless there is exactly one device serial)
is not reopened here.

## Partition write: the hide is present — closed

`frontend/app/src/pages/StorageWrite.tsx`, `PartitionWrite`:

- `:198` `const serial = confirmSerial(disk);`
- `:199-205` `if (serial === null)` returns `The partition table cannot be written from here.
  {NO_SERIAL}` **before** the refusal branch.
- `:206-212` `if ('refused' in target)` returns the specific `target.refused` text.

So the bot's order is correct: when `serial` is null the page returns early with the serial
message, and a `target.refused` that also applies is never shown. A disk that is both
refused and without a serial shows only the missing-serial message.

One precision on the bot's "being mounted" example: for the partition write it does not apply.
`writeTarget(disk, disk)` never refuses on mount state, and `PartitionWrite` has no
mount check at all. The `target.refused` reasons reachable here are the identity/by-id
refusals only (ambiguous identity, no persistent identity, no usable by-id name, or no
by-id name that agrees with the identity). A mounted disk is not one of them.

## Ext4 format: the hide is not present — open

`frontend/app/src/pages/StorageWrite.tsx`, `Ext4Format` — the order differs:

- `:245-246` `busy` (`looksFormattable`: mounted, has partitions, or used-by) returns
  `Not offered: {busy}` first.
- `:247-249` `'refused' in target` returns the specific `target.refused` text.
- `:251-253` `serial === null` returns the missing-serial message **last**.

So the ext4 panel does **not** share `PartitionWrite`'s order: a refusal (or a mounted state,
via `busy`) is shown before the missing-serial message, so it is not hidden. For a mounted
disk the panel shows `Not offered: It is mounted at …`, not the serial message.

## Result

- Partition write: **closed** — the described hide is present (`serial === null` at `:199`
  precedes `'refused' in target` at `:206`).
- Ext4 format: **open** — the described hide is not present (order is `busy` → `refused` →
  `serial === null` at `:245/:247/:251`); the panel shows the specific reason first.

Read-only; no tests were needed or run (this is a static ordering check). Only this new file
is written; `deepseek-S2-serial.md`, `deepseek-S2-vm.md`, `COUNCIL.md`, product code and the
helper are untouched.
