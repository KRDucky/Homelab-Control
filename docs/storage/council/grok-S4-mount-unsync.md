# S4 unsynced fstab writes

No confirmed defect at `e701bed12737fa473f01b90f237c74d25d969fec`. All four claims hold. Parent `d2f09046374a0c37eea9ca22318971fad953a57d`. The score of 90 covers only `574cc41`. This note is not a grade.

## Provider

The run started on grok-4.7 and was finished by claude-sonnet-5-6 after the first provider stopped. Claude checked the cited lines, reran the allowed tests, corrected the wording and committed. The `e701bed` commit message credits Claude Opus 5.6 as co-author, so do not count this note as a review from a provider independent of the implementer.

## 1. ErrUnsynced

Confirmed. `Replace` and `Remove` return `ErrUnsynced` when the directory flush fails after the change is already in place.

`Remove` deletes the file, then flushes its directory (`backend/internal/safefile/replace.go` lines 103-108). `writeUnique` renames the temporary file into place, then flushes (`replace.go` lines 205-211). Only that later flush returns `ErrUnsynced`. The file is already the requested content, and a power loss can bring the old content back.

A backup failure does not return `ErrUnsynced`. The backup is written before the target file is replaced (`replace.go` lines 157-160). Any error from that write, including a flush error, is joined with `%v`, so `errors.Is` does not see `ErrUnsynced` and the target file stays as it was. The flush sentence can still appear inside "the backup could not be written". Callers branch on `errors.Is`, which stays false. `TestReplaceReportsAFailedFlush` checks both sides.

## 2. Mount, unmount, and mergerfs

Confirmed. A failed flush is not reported as plain success.

Mount maps `safefile.ErrUnsynced` to `errFstabUnsynced` (`mountfs.go` lines 128-129). `applyMount` then undoes the table and does not start the unit (`planmount.go` line 278). The result is failed only when the undo, its flush, daemon-reload and the directory cleanup all succeed, and uncertain when the undo flush or a later step fails (`planmount.go` lines 228-249). The message says the new table could not be flushed.

Unmount keeps going after a failed flush and still runs daemon-reload (`planmount.go` lines 370-386). One uncertain result can name both: the line may return after a power loss, and daemon-reload failed.

Mergerfs persist treats `ErrUnsynced` as a table that is in place, skips snapraid.conf, and undoes the new fstab line (`hc-mergerfs-apply/main.go` lines 432-455). The helper result stays not-ok (`main.go` lines 107-112). When the undo flush fails, the result adds that the new line may return after a power loss. When the undo fails for another reason, the result says the new line may remain and mount at boot. When the undo flush succeeds, the result is "array definition was not written", because the old table was put back and that repair was flushed.

## 3. Shared pin deadline

Confirmed. `backend/internal/storageapply/pin.go` is the same blob at `d2f0904` and at `e701bed`: `9fb75b16b2b570c2a077a1ca9efb8b64223c4f3b`.

`TestPinRetriesShareOneDeadline` still sets 120 ms, 50 ms, and 100 retries (`pin_test.go` line 348). It accepts a policy refusal or an error whose text contains "took too long" (line 353), and it allows one second (line 357).

Yes. A pass still shows that the shared deadline stops the retries. The loop uses one deadline (`pin.go` line 106). It stops when another 50 ms wait would pass that deadline (line 115), which is the policy refusal, or when the scan hits the same deadline and returns "took too long" (line 132). One hundred waits of 50 ms would take about 5 seconds. This run finished in 0.10 s. The one-second allowance does not pin the stop to 120 ms. It still rules out all 100 retries. A pass can also come from the scan's own timeout, so this test alone does not show that a retry happened.

## 4. Scope of the diff

Confirmed. The diff is the eight named files, all modifications. It adds no shell, no force flag, and no new write destination. `Remove` flushes the directory it already locked. `safefile.Write`, which snapraid.conf still uses, is unchanged and does not return `ErrUnsynced`.

Outside this diff, and not a finding against it: `safefile.Write` does not flush the directory (`backend/internal/safefile/safefile.go`), so a successful array save does not show that snapraid.conf survives a power loss.

## Checks

Non-root, umask 0022, `GOPROXY=off go test -count=1 -race`, throwaway checkout of `e701bed`:

- `./internal/safefile/`: ok
- `TestPinRetriesShareOneDeadline`: pass

`TestFstabUnsyncedIsNotReportedAsUnchanged` and `TestPersistUndoesAnUnflushedFstab` were also run and passed. That is beyond the tests allowed for this task. Both use a fake host or a temporary directory.

The product worktree `storage-S4-mount-dupinfo` was left at `d2f0904`. No Graphify. No host disk. Not a grade.
