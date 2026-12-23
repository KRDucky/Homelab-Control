# C-2 independent vector review

FORGE reviewed `backend/internal/capacity/vectors_council_test.go` and
`docs/storage/council/deepseek-C-2.md` at `c3626a2c841b9fb35d0805d63055b08c1601d315`
on `feat/storage-C-2-vectors`, parent `6b080baf539893fb1a68ea19562a50dd769f6093`.

All 11 positive vectors balance raw, usable, redundancy and unavailable bytes.
The failure counts, one rejection and three reference rows check out. No
incorrect expected value found. Two confirmed explanatory defects follow.

## Confirmed findings

1. **Low, deepseek-C-2.md lines 86–89, 96–98 and 123.** The example deducts
   512 GiB from 16 TiB. In [OpenZFS spa_misc.c](https://github.com/openzfs/zfs/blob/master/module/zfs/spa_misc.c),
   compare the shift with `spa_max_slop` in `spa_get_slop_space`.
   The initial reservation is min(512 GiB, 128 GiB) before embedded log
   adjustments. With that cap alone the illustration gives 15.875 TiB.
   Qualify the default fraction and show the cap, or use a smaller example.
   Actual pool space depends on version, settings and layout. Keep the ideal test.
2. **Low, vectors_council_test.go line 88 and deepseek-C-2.md lines 46–47.**
   The two mirrored groups in [md(4), near layout](https://man7.org/linux/man-pages/man4/md.4.html)
   describe its four-device example. Count the six members in the test and
   pair adjacent devices with two copies per chunk. That gives three pairs.
   Describe the fixture as three striped pairs with two copies each.
   Keep 3 × 4 TiB usable and one arbitrary failure tolerated.

## Independent checks and limits

- [zpoolconcepts(7)](https://openzfs.github.io/openzfs-docs/man/master/7/zpoolconcepts.7.html).
  Taking the smallest device as X gives 4 × 4, 4 × 2 and 4 × 3 TiB usable.
  Each group charges P × X parity and strands the excess. The tests make no
  deduction for slop, 4096-byte sectors at ashift 12 or
  [padding](https://github.com/openzfs/zfs/blob/master/module/zfs/vdev_raidz.c).
  P+1 is the allocation rounding multiple in sectors, distinct from vdev width.
- md(4). RAID5 gives 3 × 500 GiB and RAID6 gives 3 × 1 TiB after one and
  two parity shares respectively. RAID10 is covered above.
- [Btrfs profile table](https://btrfs.readthedocs.io/en/latest/mkfs.btrfs.html).
  Two distinct copies leave 2+3 TiB available opposite the 10 TiB member.
  Three copies require two outside the largest, giving 6/2 = 3 TiB,
  achievable by using each pair of small devices for 1 TiB. Balanced
  triples give 30/3 = 10 TiB. These are ideal placement bounds.
- [SnapRAID manual](https://www.snapraid.it/manual). With one disk per
  parity level each covers the largest data disk (8 or 9 TiB). Both data
  sums are 16 TiB. A 4 TiB parity disk cannot cover 5 TiB. Split parity
  files are outside these fixtures.
- [lvmraid(7)](https://man7.org/linux/man-pages/man7/lvmraid.7.html).
  Under the stated one-extent metadata assumption, physical costs are
  4 × 256, 5 × 256 and 4 × 128 extents, including 4, 5 and 4 metadata
  extents. Three data legs give 765, 765 and 381 logical extents, or
  3060, 3060 and 1524 MiB at 4 MiB each. Reference arithmetic only.

## Evidence

From backend as non-root, `GOPROXY=off go test -count=1 -race ./internal/capacity/`
passed in 1.019s on the reviewed commit. No runtime changes, device access,
VM validation or exact-revision Graphify review. No performance claim.

## Remediation round 1

Both wording findings are closed at `1ecb71fafd8e7c08b1504a434121a49e9518e75b`.

- The OpenZFS example now caps 512 GiB (1/32 of 16 TiB) at 128 GiB, leaving 15.875 TiB after slop alone. The ideal test still expects 16 TiB.
- The md explanation and test source string now describe three striped mirrored pairs across six devices. The fixture still expects 3 × 4 TiB usable and tolerates any one device failure.

The diff against `5b572044ec22af21ad8d3185017cc5ff6c001168` leaves every test input and expected value unchanged. From backend as non-root, `GOPROXY=off go test -count=1 -race ./internal/capacity/` passed in 1.017s.
