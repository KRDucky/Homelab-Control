# S4-MOUNT-INTEGRATE-R1 — read-only check of the mount integration merge

- Read target: `574cc41ca27570cec0f6df1daffd2b1583cbe69c` on `fix/S4-mount-integrate` (merge). Parents `deef2be0e7ffe712e2357b27b7f00179549a586e` (corrected mount branch) and `eb79912bf5c1ca8d2e4682b6d79fae5dd688dc8d` (main). Tree clean, no conflict markers in Go/TS sources.
- Read-only review of a merge I did not write. No grade, no product-code edits, no push of product branches. Tests were reported passing and were not re-run here.

## Verdict

All seven claims are present. No confirmed findings.

## 1. Device commands still write through the pinned fd; systemctl gets no device — present

`backend/cmd/hc-storage-apply/run.go`: `pinnedDevice = "/dev/fd/3"` (46–48); `childArgs` (90–101) replaces the device path with `/dev/fd/3` only for a `UsesDevice` command and refuses a non-device command given `dev != nil` ("this command takes no device", 98); `command` passes `dev` as `cmd.ExtraFiles` (107–109), i.e. fd 3. `backend/internal/storageapply/grammar.go` `UsesDevice` (72–74) returns true only for `sfdisk`/`mkfs.ext4`, so `systemctl` never gets one. Confirmed by `main_test.go:90` ("systemctl never gets a device").

## 2. Broker storage-apply test still covers MountFS and the by-id check — present

`backend/internal/broker/ops/storageapply_test.go`: `applyHost` embeds `storageapply.MountFS` (36) and `Run` delegates `systemctl` to a `*memMounts` fixture (84–89). Mount-through-helper coverage is in `storagemount_test.go` (`TestMountAndUnmountThroughTheHelper`, 84). The by-id check from main is `canonicalExt4Identity` (`ext4format.go:81`) + `ext4IdentityAgrees` (`ext4format.go:119`), exercised by `TestExt4IdentityAgrees` (`storageapply_test.go:509`).

## 3. plan.go has one pin/review block and still dispatches a mount — present

`backend/internal/storageapply/plan.go` `Apply`: one `review` (224), mount dispatch `if p.mount != nil { return applyMount(...) }` (240–242), one `host.Pin` (243), and one held-open re-review (252). No duplicate pin/review block (grep shows a single `host.Pin` and a single `again, err := review`).

## 4. Storage-apply tests still cover systemctl tooling — present

`backend/internal/storageapply/planmount_test.go`: `"no systemctl"` → `CodeUnavailable` (257); `TestSystemctlGrammar` (382); `TestUnmountReconcilesSystemctlErrors` (432). `storageapply_test.go` `FakeHost.Tooling` maps mount kinds to `systemctl` (88–93). `planmount.go:56–57` refuses when `RequiredInstalled("systemctl")` fails.

## 5. StorageWrite.tsx still imports mount and write pieces — present

`frontend/app/src/pages/StorageWrite.tsx` imports both the mount pieces (`applyMount`, `applyUnmount`, `planMount`, `planUnmount`, lines 8, 10, 12, 14) and the write pieces (`applyExt4Format`, `applyPartitionWrite`, `planExt4Format`, `planPartitionWrite`, `stepUp`, lines 7, 9, 11, 13, 15), plus `suggestMountPath`/`validMountPath` and `confirmSerial`/`writeTarget` from `../storageWrite` (20–27).

## 6. A refusal still says that nothing ran — present

`backend/internal/storageapply/pin.go` refusal texts say "nothing was written" (79, 81, 92, 97, 116, 130–132, 144); `plan.go:253` ("nothing was written"); `protocol.go:100` ("Refused ran nothing"). OpenAPI 403s keep "nothing ran" (`schemas/openapi/homelab-control.v1.yaml` 4657, 5542, 5573, 5604, 5630, 5660). Broker test `TestApplyRefusalSaysNothingRan` (`broker/ops/storageapply_test.go:545`) asserts this.

## 7. Earlier mount sentences preserved — present

- Already-mounted path says "is already a mount point": `backend/internal/storageapply/mountfs.go:168` (`refuse(CodePolicy, path+" is already a mount point")`).
- Partition/format refusal does not mention the filesystem table: `plan.go` digest switch (228–238) gives `KindPartitionGPT` → "the disk or partition layout changed since review" and default (format) → "the disk changed since it was reviewed"; only mount/unmount name `/etc/fstab`.
- A connection that never went out is not reported as uncertain: `backend/internal/api/mountapply.go:105` checks `!errors.Is(err, brokerclient.ErrNotSent) && !errors.As(err, &pe)` before the `outcome_unknown` branch; `client.go` returns `ErrNotSent` for nil socket (155) and dial failure (171) but plain `ErrUnavailable` for a lost reply after the write (182), so the write-attempt case stays `outcome_unknown`.

## Tests

Not run here; the merge's reported passing tests are not treated as proof. Each claim was verified by reading the cited files at `574cc41`. No grade, no push.
