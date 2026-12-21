<!-- SPDX-FileCopyrightText: 2026 The Homelab Control Authors -->
<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# HC-040 core memory baseline

Measured 2026-12-21 on Ubuntu 26.10, Linux 7.3.0-11-generic amd64, Go 1.27.5,
Python 3.14.8, UID 1000. Base is KRDucky/Homelab-Control
`2f757a378658896b997713ee67e7b20841d9f0e2`. Fixed is the working tree with
the ParseMounts change in this PR. Both used the same embedded frontend.
The table records source-build observations. Installed packages, systemd
isolation, TLS, browser memory and disposable VMs are outside this run.

## Observations

The [planning budget](../../ui/08-PERFORMANCE-AND-TESTING.md#82-budgets-ci-enforced-once-the-build-step-measures-them)
is 40 MB RSS for hc-api with five sessions. The largest sampled API RSS was
25,428 KiB before and 23,608 KiB after. The largest reported API high-water
marks were 27,916 and 26,828 KiB respectively. Both fit the planning budget
even using decimal MB. The budget applies to hc-api alone. No broker limit
or installed-system acceptance criterion was inferred.

Median KiB from three separate starts per variant, with all 84 observations
in [samples.csv](samples.csv). RSS and proportional set size (PSS) come from
Linux smaps_rollup. VmHWM is the kernel's process high-water estimate.

| Process and phase | Base RSS | Fixed RSS | Base PSS | Fixed PSS |
| --- | ---: | ---: | ---: | ---: |
| API after health | 16,352 | 16,456 | 16,336 | 16,440 |
| API after UI assets and five sessions | 17,856 | 17,996 | 17,840 | 17,980 |
| API after first overview round | 22,756 | 23,232 | 22,740 | 23,216 |
| API after fourth round | 22,692 | 23,472 | 22,676 | 23,456 |
| API after five idle seconds | 22,692 | 23,472 | 22,676 | 23,456 |
| Non-root broker after five idle seconds | 10,844 | 11,048 | 10,828 | 11,032 |

These small samples show no reliable reduction in whole-process RSS.
Idle API RSS actually increased by 780 KiB at the median. Go heap reuse,
binary mappings, procfs contents and collection timing can vary. This short
exercise cannot bound long-running memory growth or concurrency peaks.

## Confirmed findings and fix

1. The two-second overview cache in backend/internal/api/server.go keeps the
   latest result until replaced. In hostinfo.ParseMounts, substrings from
   Scanner.Text retained full lines, including large unused mount options.
   A synthetic 1,024-row table with 2,048 padding bytes per row retained
   2,359,296 bytes in scanner text alone after GC. The parser now walks
   bytes and copies only the returned fields. It stops option scanning at
   the first exact ro token. The change also avoids per-line option slices.
2. Scanner silently discarded a 70 KiB mount line and all following records
   despite the collector's 4 MiB input cap. TestMountLongOptions failed with
   an empty result on the original source. It now checks both records, octal
   escapes, exact option matching and independence from the input buffer.
   TestMountManyOptions exercises 12,000 options followed by ro. The existing
   large-table and blocked-statfs tests still apply.

Synthetic benchmark medians from three runs, Ryzen 9 9900X, GOMAXPROCS 24.
The heap profile keeps a single parsed result live, without the source buffer.
It measures the parser's retained allocations, not the complete API.

| Extra bytes per row | Variant | ns/op | B/op | allocs/op |
| ---: | --- | ---: | ---: | ---: |
| 0 | Base | 177,923 | 339,843 | 3,085 |
| 0 | Fixed | 164,738 | 155,477 | 3,083 |
| 2,048 | Base | 2,779,164 | 2,633,607 | 3,085 |
| 2,048 | Fixed | 1,431,985 | 155,472 | 3,083 |

For long options the parser allocated 94.1% fewer bytes per call. In the
one-iteration heap profiles, cumulative in-use bytes attributed to ParseMounts
fell from 2,416,640 to 90,112. This is a controlled stress case. Real mount
tables differ, and the collector filters mount types before caching.

## Reproduce

Use isolated checkouts, one at the base and one with this fix. For the base,
copy only the new benchmark test file and the Python measurement script into
the same relative paths. Build and run as a non-root user on Linux with
Python 3.11+ and access to your own children's procfs. The build uses the
repository's stripped Go flags without release version injection.

```sh
make frontend
mkdir -p build
(
  cd backend
  for bin in hc-api hlctl hc-broker; do
    CGO_ENABLED=0 go build -trimpath -ldflags '-s -w -buildid=' -o ../build/$bin ./cmd/$bin
  done
)
for i in 1 2 3; do python3 -I tests/integration/core_memory.py; done
cd backend
go test -run '^$' -bench '^BenchmarkParseMounts$' -benchtime=400ms -benchmem -count=3 ./internal/hostinfo
out=$(mktemp -d)
go test -o "$out/host.test" -run '^$' -bench '^BenchmarkParseMounts$/option_bytes_2048$' -benchtime=1x -memprofile="$out/heap" -memprofilerate=1 ./internal/hostinfo
go tool pprof -top -inuse_space -unit=bytes "$out/host.test" "$out/heap"
```

The script starts private children, following tests/integration/run-hc-e2e.sh.
It requires a fresh SQLite database, five distinct authenticated sessions for
one temporary administrator, and successful HTTP responses. It fetches the
embedded index and its initial JS and CSS, then makes four rounds of five
sequential overview requests, 2.1 seconds between rounds. Finally it waits
five seconds without forcing GC. No additional process remains running.

The API uses ephemeral loopback HTTP and no broker connection. The separately
measured idle broker uses a private Unix socket in non-root development mode.
The harness uses a random password on stdin, temporary state and private
logs. Only metrics and executable digests are emitted. Host overview reads
the local system's normal unprivileged inventory. Use an isolated development
host. No production credentials, operations or service management are needed.

The production change is confined to mount parsing. The 4 MiB read cap,
filesystem selection, network probe exclusions, statfs timeout and cache
lifecycle are unchanged. No new access, routes, retention of raw mount
options, dependencies or configuration changes are introduced.
