# DeepSeek read-only check: S2 pin r5

- **Agent:** ANALYST / DeepSeek (task S2-pin-r5)
- **Checked commit:** `ea2195053625f15c1ff21004d04d4ffcdbf6c2a9` on `origin/feat/storage-c31-pin`
  (PR 239), parent `45571fbd38399a57c0456d9491febfa45ed5b359`. This commit is not on main
  (`aac08377`) or the mount/LVM/mkfs tips.
- **Verdict:** all three claims are **present**. Findings are from reading the code and running the
  tests, not from the commit message.

## Claim 1 — the scan reads every thread's descriptor table (`/proc/<pid>/task/<tid>/fd`); caps 65,536 / 4,194,304: present

`backend/internal/storageapply/pin.go`:

- `:27` `maxScanProcs = 1 << 16` (65,536) — unchanged.
- `:28` `maxScanFDs = 1 << 22` (4,194,304) — raised from `1 << 20`.
- `:125-126` the `openers` doc comment says every thread's descriptor table is read, because a
  thread may have its own table after `unshare(CLONE_FILES)`, which `/proc/<pid>/fd` does not show.
- `:166-181` `tasks := proc + "/" + name + "/task"`; when `task/` is absent it falls back to
  `/proc/<pid>/fd` (`:170`), otherwise it walks the task directory with `eachEntry(tasks, ...)` and
  scans each `tasks + "/" + tid + "/fd"` (`:176`).

`docs/adr/0019-storage-write-helper.md` scan paragraph now names `/proc/<pid>/task/<tid>/fd` and
"at most 65,536 processes and 4,194,304 files". Test `TestPinFindsAThreadWithItsOwnFileTable`.

## Claim 2 — every scan pass and wait shares one deadline; `PinBudget` is 30 s; the broker budgets add it: present

`backend/internal/storageapply/pin.go`:

- `:31` `pinTimeout = 30 * time.Second` (replaces the 20 s `scanTimeout`); `:36`
  `PinBudget() = pinTimeout`.
- `:106` `deadline := time.Now().Add(pinTimeout)` is created once in `Pin`, passed to `openers`
  (`:108`) and into every `eachEntry` call (each batch checks the deadline).
- `:115` the wait loop also shares the deadline: `try >= openerRetries ||
  time.Now().Add(openerWait).After(deadline)`.

Broker budgets:
- `backend/internal/broker/ops/ext4format.go:41` `budget: storageapply.MkfsTimeout +
  storageapply.PinBudget() + time.Minute`.
- `backend/internal/broker/ops/partapply.go:41` `budget: storageapply.PartitionTimeout +
  storageapply.PinBudget() + 2*time.Minute`.

Tests `TestPinRetriesShareOneDeadline` and `TestStorageWriteBudgetsCoverThePin`.

## Claim 3 — the fake host records pin arguments; Apply pins the reviewed device with its related devices (whole disk and partition): present

`backend/internal/storageapply/storageapply_test.go`:

- `:45-46` `FakeHost` gains `PinArgs [][]string` ("each pin's by-id path, device number and related
  devices").
- `:78` `Pin` records `append([]string{byID, rdev}, related...)`.
- `:805` `TestApplyPinsWithTheReviewedRelatedDevices` covers "whole disk" (`gptReq`, related
  `["254:1","254:2"]`) and "partition" (`mkfsReq` on `...-part1`, related `["254:0","254:2"]`),
  asserting `len(h.PinArgs) == 1` and the pinned `[byID, rdev, related...]` equals the reviewed set
  (`:830-831`).

## Left open (as the commit states, not defects here)

- Round-3 finding 1: the exclusion ends before the command (council F1/F2).
- Round-3 finding 3: the child keeps broad capabilities (council F3/F5).

## Evidence

Ran (non-root, `GOPROXY=off`, `umask 0022`, fixtures only, no host disk):

```
cd backend && umask 0022 && GOPROXY=off go test -count=1 ./internal/storageapply/ ./internal/broker/ops/
```

Result: both packages `ok`. The four regression tests pass individually:
`TestPinFindsAThreadWithItsOwnFileTable`, `TestPinRetriesShareOneDeadline`,
`TestApplyPinsWithTheReviewedRelatedDevices`, `TestStorageWriteBudgetsCoverThePin`.

Read-only; only this new file is written. `COUNCIL.md` and product code are untouched.
