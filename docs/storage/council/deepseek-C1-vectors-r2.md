# C1-vectors-r2 — read-only check of the LVM vector fixture, round 2

- Read target: `9a42fe758370462d9e95f4a21bc317ac3a6b5043` on `origin/fix/capacity-review` (PR #244). Parent `553e3515c46788f007cf26769ef751d6f7c09c5b`.
- Files changed by the commit: `backend/internal/capacity/testdata/lvm-vectors.sh`, `tests/vm-fixtures/lvm-vectors-test.sh`. The production estimator is unchanged and was not re-read.
- The number 86 in the commit subject is a Codex note, not a grade of `9a42fe7`. The number 84 is not a grade of `553e351`. Scores of 93 cover only `4fe77a85` and `1ecb71fa`.
- ADR 0019 stays Proposed. This is not a release. No grade.

## Verdict

All six claims are present.

## 1. Single-attempt cleanup — present

`backend/internal/capacity/testdata/lvm-vectors.sh`:
- `cleanup()` (line 70) sets `CLEANED=1` at its first line (71), then runs each step exactly once in order with no retry loop: `vgremove` (76), `pvremove` (84), per-device `losetup -d` (94), per-image `rm -f --` (111).
- A failed step sets `ok=0` and appends the resource to `KEPT` (lines 117–120); the exit trap reports it under "left in place" (131–132) and never retries it.
- `on_exit()` (125) runs `cleanup` only when `CLEANED` is not 1: `[ "$CLEANED" = 1 ] || cleanup || rc=1` (129). A case stopped before its own cleanup has `CLEANED=0` (set in `run_case`, line 168), so the trap cleans it; a cleanup that already ran (and failed) has `CLEANED=1`, so the trap does not repeat it.
- Stub tests confirm single-attempt: "vgremove fails once", "pvremove fails once", "detach fails once" assert the failed step ran exactly once and was not retried (test lines 165–174).

## 2. Loop ownership — present

- At attach, `BACK[$d]="$(stat -c %i -- "$img") $img"` (line 179) records the backing inode and path.
- `backing()` (37–39) prints a device's inode and path via `losetup -O BACK-INO,BACK-FILE`; `owned()` (44–52) compares it to `BACK[$d]`.
- `owned` is called immediately before every write step: `pvcreate` (183), `vgcreate` (186), `vgremove` (76), `pvremove` (84), and `detach` (94). A device that changed hands returns 1 and is left alone (cleanup skips and names it).

## 3. Deferred detach — present

- `gone()` (56–62) waits up to 5 s (50 × 0.1 s) for the device to drop the image, returning 0 only once `backing` no longer matches `BACK`.
- Detach requires `owned "$d" && losetup -d "$d" && gone "$d"` (94); on failure the device goes to `left` and its image to `keep` (97–99), and the image loop skips anything in `keep` (108), so the image is kept and named.

## 4. Measurements — present

`run_case` (lines 209–223):
- Positive, extent-aligned LV size: `[[ $bytes =~ ^[1-9][0-9]*$ ]]` (211) and `[ $((bytes % PE_BYTES)) -eq 0 ]` (212).
- At least the requested count and less than one stripe over: `[ "$real" -ge "$lo" ] && [ "$real" -lt $((lo + st)) ]` (215).
- Group extent count equals its PVs: `[ "$vg_pe" -eq "$total" ]` (220).
- Allocation inside the group and at least the LV: `[ "$vg_free" -le "$vg_pe" ] && [ "$alloc" -ge "$real" ]` (222), where `alloc=$((vg_pe - vg_free))` (221).

## 5. Stub state — present

`tests/vm-fixtures/lvm-vectors-test.sh`:
- Attachments: the `losetup` stub writes each loop's inode/path to `loop.loop$n` (49) and reads it for `-n` (42–45).
- PVs: `pvcreate` appends to `state/pvs` (54–56); `pvremove` removes them (66).
- Group by real name: `vgcreate` stores `echo "$4" > state/vg` and the PV list in `state/vg.pvs` (67–70).
- `pvremove` refuses a PV still in a group: line 62 (`grep -qx -- "$d" "$st/vg.pvs"` then exit 5).
- All-cases check: "nine groups created" `times vgcreate 9` (213), "nine vgremoves" `times vgremove 9` (216), matching removals via `diff` of created names vs `state/removed` (214–215), ordering via "each pvremove right after its vgremove" (217–218) and "detaches only after the pvremove of their case" (219–220), and "nine measurements" `wc -l = 9` (209).

## 6. Removal failures — present

- Image removal: a failed `rm -f -- "$img"` is reported ("could not remove", 112) and sets `ok=0`; the `FAIL_RM` case (test 175–178) asserts the failure is named and each image is attempted once, with expected exit 1.
- Directory removal: a failed `rmdir -- "$W"` is reported (135) and fails the run; the `FAIL_RMDIR` case (test 179–182) asserts it is named with exit 1.

## Three shadowed mutations

The commit states three mutations are shadowed by another check by design. That is visible in the code, and each is a subsumed check rather than a new defect:
- Trap guard after self-clearing cleanup: `[ "$CLEANED" = 1 ] || cleanup` (129) is not re-exercised after a self-clearing cleanup, because `cleanup` sets `CLEANED=1`.
- Zero size under `real >= lo`: a mutation of the positive-size regex (211) would still fail the `real >= lo` check (215), since real 0 is less than lo.
- Free over group under `alloc >= LV`: a mutation of `vg_free <= vg_pe` (222) would still fail `alloc >= real`, since a free larger than the group makes `alloc` negative.

## Tests run

`bash tests/vm-fixtures/lvm-vectors-test.sh` against the stub commands (no root, no devices, no host disks): all 60 checks pass, exit 0. The full lab script, `make check`, and any VM were not run, per scope.
