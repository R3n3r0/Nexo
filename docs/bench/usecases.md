# Use case benchmarks

End-to-end Go benchmarks of the use cases of Nexo (`test/perf`, `make bench-usecases`): a server started in the
test process (`internal/testutil`, the same as the integration tests) and real clients on the loopback, aws-sdk-go-v2
for S3 and plain HTTP for the players, the share links and the websites. They complement the `warp` runs of the
[main page](README.md), which measure raw throughput against a built binary, and the micro-benchmarks of the
packages: here every case is an operation a user performs, with its latency.

## 1. Cases

Every case runs in every mode of `NEXO_PERF_MODES` (§3). Besides `ns/op`, each one reports the median and the
99th percentile of the latency of one operation (`p50-ms`, `p99-ms`); the transfers report `MB/s`, the
concurrent cases (`-parallel`, 4 × GOMAXPROCS clients) `ops/s`.

| Case | Sub-benchmarks | Use case |
|------|----------------|----------|
| `SmallObjects` | `put-4KiB`, `get-4KiB`, `head`, `delete`, `get-4KiB-parallel`, `put-4KiB-parallel` | objects of a web application (thumbnails, JSON, avatars) |
| `Transfers` | `put-1MiB`, `get-1MiB`, `put-32MiB`, `get-32MiB`, `get-range-1MiB-of-32MiB`, `get-1MiB-parallel` | documents and media files, the ranges of a player seeking or of a resumed download |
| `Multipart` | `upload-32MiB-4x8MiB` | a backup or a large upload: 4 parts of 8 MiB sent at the same time, then completed |
| `Listing` | `page-1000-keys`, `root-folders`, `one-folder`, `all-keys-paginated` | the console and the sync tools browsing 2000 objects in 20 folders (`keys/s`) |
| `Versioning` | `put-version-4KiB`, `get-old-version`, `list-versions` | backups and documents with history |
| `Authorization` | `root`, `iam-user-policy`, `presigned-url`, `anonymous-bucket-policy`, `iam-user-policy-parallel` | the same 4 KiB GET by every kind of caller: the difference from `root` is the cost of the authorization (a policy with an `IpAddress` condition and a `Deny`, a share link, a public bucket policy) |
| `Quota` | `put-4KiB-no-quota`, `put-4KiB-hard-quota`, `put-4KiB-hard-quota-parallel` | the writes of a tenant whose bucket has a hard quota, against a bucket without |
| `Mixed` | `45get-30head-15put-10delete` | the `warp mixed` workload: objects of 1–256 KiB, concurrent clients |
| `VideoStreaming` | `full-playback`, `segment`, `viewers-parallel` | a player on a stream share: master and media playlist, init segment and every segment of the HLS packaged on the fly, without credentials |
| `Website` | `index`, `spa-route`, `asset-48KiB-parallel` | a static website served by a distribution on its own domain (`Host` header), with the SPA fallback |

The writes overwrite a bounded set of keys (at most 1000 per case, 4 for the large objects), so a long
`-benchtime` does not fill the disk: a run in the three modes uses a few hundred MiB in the temporary directory.

## 2. Results

A single run (`make bench-usecases PERF_MODES=snsd,snmd,cluster`, `-benchtime 1s`) on this machine:

| Item | Value |
|------|-------|
| Date | 2026-12-04 23:26 UTC |
| CPU | Apple M3 Pro (arm64), 11 cores |
| RAM | 36 GiB |
| OS | macOS 26.6.2, kernel 25.6.0, APFS on the internal SSD |
| Go | go1.27.2 darwin/arm64 |

Client and servers share the CPU (the cluster runs its 4 nodes in the same process): the numbers measure the
software stack and compare the modes and the cases with each other, not the hardware of a production deployment.
A single run carries ±10–20% of noise on the tails; the medians are steadier.

Latency, median / p99 in ms, one client at a time:

| Case | SNSD | SNMD (EC 2+2) | Cluster (4 × 2, EC 4+4) |
|------|------|---------------|-------------------------|
| PUT 4 KiB | 0.50 / 1.5 | 0.87 / 2.6 | 3.5 / 10.3 |
| GET 4 KiB | 0.21 / 0.75 | 0.32 / 0.88 | 1.6 / 4.3 |
| HEAD | 0.23 / 1.1 | 0.32 / 1.5 | 0.94 / 2.2 |
| DELETE | 0.44 / 0.71 | 0.73 / 2.8 | 3.5 / 10.7 |
| PUT 1 MiB | 3.5 / 7.8 | 4.5 / 8.4 | 9.3 / 23.4 |
| GET 1 MiB | 0.30 / 0.50 | 0.79 / 2.0 | 2.7 / 7.5 |
| PUT 32 MiB | 81 / 95 | 114 / 153 | 115 / 152 |
| GET 32 MiB | 3.6 / 8.6 | 10.7 / 12.7 | 17.7 / 22.6 |
| GET range 1 MiB of 32 MiB | 0.34 / 0.71 | 0.80 / 1.8 | 4.2 / 9.0 |
| Multipart 32 MiB (4 × 8 MiB) | 27 / 276 | 39 / 134 | 68 / 230 |
| LIST page of 1000 keys | 27 / 29 | 38 / 69 | 106 / 173 |
| LIST root folders (20 prefixes) | 1.5 / 2.6 | 2.3 / 8.6 | 7.3 / 12.1 |
| LIST one folder (100 keys) | 3.0 / 4.0 | 3.9 / 11.3 | 12.9 / 24.1 |
| PUT version 4 KiB | 0.56 / 0.82 | 0.94 / 2.7 | 4.8 / 9.1 |
| GET old version | 0.23 / 0.31 | 0.35 / 1.5 | 1.8 / 4.4 |
| LIST versions (1000) | 7.2 / 8.4 | 8.0 / 17.2 | 17.7 / 30.3 |
| GET as root | 0.21 / 0.30 | 0.31 / 0.83 | 2.0 / 5.1 |
| GET as IAM user with policy | 0.23 / 0.29 | 0.34 / 0.68 | 1.7 / 4.4 |
| GET presigned URL | 0.19 / 0.78 | 0.30 / 1.3 | 1.5 / 4.3 |
| GET anonymous (bucket policy) | 0.15 / 0.52 | 0.26 / 0.88 | 1.4 / 3.2 |
| PUT 4 KiB, no quota | 0.50 / 1.7 | 0.86 / 3.0 | 3.4 / 10.4 |
| PUT 4 KiB, hard quota | 0.51 / 0.84 | 0.86 / 1.3 | 6.0 / 24.6 |
| HLS full playback (2 playlists + 4 segments) | 1.1 / 3.3 | 2.5 / 10.3 | 8.6 / 16.9 |
| HLS one segment | 0.34 / 0.86 | 0.94 / 3.3 | 2.8 / 7.2 |
| Website index | 0.09 / 0.41 | 0.20 / 1.1 | 0.67 / 2.3 |
| Website SPA route | 0.13 / 0.54 | 0.26 / 0.88 | 1.2 / 3.1 |

Throughput:

| Case | SNSD | SNMD | Cluster |
|------|------|------|---------|
| PUT 32 MiB | 368 MB/s | 274 MB/s | 258 MB/s |
| GET 32 MiB | 8689 MB/s | 3076 MB/s | 1848 MB/s |
| Multipart 32 MiB | 742 MB/s | 511 MB/s | 314 MB/s |
| LIST, every key page by page | 35 500 keys/s | 21 700 keys/s | 5 570 keys/s |

Under concurrency (44 clients), ops/s and p50 / p99 in ms:

| Case | SNSD | SNMD | Cluster |
|------|------|------|---------|
| GET 4 KiB | 19 010 (1.4 / 12) | 7 570 (4.6 / 23) | 1 394 (29 / 84) |
| PUT 4 KiB | 5 518 (5.8 / 33) | 1 512 (20 / 185) | 583 (73 / 130) |
| GET 1 MiB | 8 334 (4.3 / 23) | 3 214 (11 / 49) | 639 (64 / 159) |
| GET as IAM user | 17 709 (1.6 / 13) | 7 408 (4.7 / 28) | 1 643 (25 / 58) |
| PUT 4 KiB, hard quota | 6 646 (5.1 / 26) | 1 286 (23 / 194) | 524 (77 / 189) |
| Mixed 45/30/15/10 | 8 712 (3.4 / 30) | 2 448 (12 / 94) | 973 (35 / 143) |
| HLS viewers (whole playbacks) | 4 136 (9.3 / 39) | 1 587 (24 / 97) | 288 (146 / 221) |
| Website asset 48 KiB | 31 090 (0.65 / 7.4) | 15 009 (2.2 / 15) | 3 313 (12 / 31) |

## 3. Findings and fixes

The tables of §2 are those of the first run, before the fixes below; the fixes were measured with repeated,
alternating runs of the code before and after (the machine was shared with other work, load average 15–19, so
single runs vary by ±30%).

- **Authorization is cheap.** An IAM user whose policy has a condition and a `Deny` costs 0.02–0.03 ms over root
  in SNSD and SNMD; presigned and anonymous GETs are as fast as root or faster (no header signature to verify).
- **Hard quota in a cluster: the scanner usage was read on every write (fixed).** Until the scanner has computed
  the usage of the deployment, `scanner.Usage` found no `usage.json` and did not cache the miss: every write to a
  bucket with a quota read `usage.json` from every drive, one after the other, the remote ones over the RPC. The
  miss is now cached as long as a usage (5 s), the drives are read in parallel and the concurrent callers share
  one read (`TestUsageCachesMisses`: 4 reads instead of 128 for 32 callers on 4 drives). A 4 KiB PUT with a quota
  in the cluster: median 4.0–4.3 ms → 3.1–3.2 ms, as without a quota (3.1–3.6 ms).
- **Hard quota in a cluster: the walks on the write path (by design, kept).** In a cluster, every write to a
  bucket with a quota waits for a walk of the whole bucket once its base is older than 1 s, so that the writes of
  the other nodes count: the p99 stays at 30–75 ms against 6–10 ms without a quota, and the cost of the walk
  grows with the bucket. Walking in the background while the bucket is far from its quota was tried and
  rejected: the writes of the other nodes can be large (a 5 MiB part against an 8 MiB quota), and
  `TestBucketQuota` in the cluster caught a bucket accepted beyond its quota. A cheaper exact design would
  exchange the per-node counters of the writes over the RPC instead of walking.
- **False lock conflicts between unrelated keys (fixed).** The placement locks of the drives were 256 hash
  stripes: every write under `obj/` holds the lock of the prefix `obj` for reading, and a key whose stripe matched
  it (about 1 key in 256) waited for every writer under the prefix while stalling the new ones. The locks are now
  those of the exact names (a sharded table of reference-counted locks): only real conflicts (`k` against `k/x`,
  the same key) wait. Under concurrent 4 KiB PUTs in SNMD the time spent waiting on mutexes fell from 69 s to 4.6 s
  of a 5 s profile, and `BenchmarkLockPlacement` (44 writers of 1000 keys under one prefix) does 2.7–4.7 µs/op
  against 3.7–6.9 µs/op. The p99 of concurrent PUTs in SNMD does not move on this machine: the CPU profile is
  90% system calls (`rename`, `mkdir`, `open` on APFS), the bound is the file system.
- **Directory creation racing a prune on macOS (fixed).** A `mkdir` in a directory being removed by a concurrent
  delete answers `EINVAL` on APFS instead of `ENOENT`, which `mkdirAll` did not retry:
  `TestLocalBehavior/ConcurrentPlacementWithDeletes` failed 11–15 times out of 20, now 0 out of 30 (10 with the
  race detector).
- **Debug logs in the benchmarks.** The test servers log at debug level: one line per request in the log ring of
  the console. `testutil.Quiet` (used by the benchmarks) keeps the default level of the server, as in production.
- **Unaligned ranges in erasure-coded modes (expected).** A 1 MiB range at an arbitrary offset of a 32 MiB object
  costs more than a whole 1 MiB object in the cluster (3.8–3.9 ms against 2.5–2.7 ms over three runs): it spans
  two erasure blocks of 1 MiB, so twice the shards are read and verified. Players asking for ranges aligned to
  1 MiB avoid it.
- **Listing in the cluster (by design).** 5.6–9.5k keys/s, around the TP-04 goal (≥ 10k keys/s); SNSD (35k) and
  SNMD (22k) meet it. Every listing walks the 8 drives of the set and opens the `xl.meta` of every key on each,
  to apply the listing quorum (a key is listed when a read quorum of drives hold it); the CPU profile is 87%
  system calls. Asking only a read quorum of drives would halve the work but change what a listing shows after
  a failed write: a decision of design, not taken here. The in-process cluster also shares the CPU with the
  client and the other nodes: to be remeasured on separate nodes.

## 4. Running

```sh
make bench-usecases                                    # SNSD and SNMD, 1 s per benchmark
make bench-usecases PERF_MODES=snsd,snmd,cluster       # the three modes (about 3 minutes on the machine of §2)
make bench-usecases BENCH=UseCases/snmd/Listing BENCH_TIME=3s BENCH_COUNT=6
# the placement locks of a drive in isolation
go test -run '^$' -bench LockPlacement -count 6 ./internal/service/storage/
# directly
NEXO_PERF_MODES=cluster go test -run '^$' -bench 'UseCases/cluster/Quota' -benchtime 2s -count 3 ./test/perf/
```

`make bench-usecases` saves the output with the description of the machine (`test/bench/machine.sh`) in
`bin/bench/usecases/<date>.txt`. To compare two versions, run the same cases with `BENCH_COUNT=6` (or more) on
each and compare them with `benchstat old.txt new.txt`: `benchstat` reads `p50-ms`, `p99-ms`, `ops/s` and `keys/s`
as any other unit. The `-bench` pattern matches level by level (`UseCases/<mode>/<case>/<sub-benchmark>`): a
`/` inside parentheses breaks it, use one pattern per case.
