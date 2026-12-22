# Proposal: insights (access telemetry, tiering suggestions, space forecasts)

Status: **accepted**; phase 1 implemented (advisory only), phase 2 deferred (see §8).

## 1. Summary

Nexo already knows how much data every bucket and top-level prefix holds (the scanner, `usage.json`), and it
can move data to cheaper storage (the lifecycle transitions to the remote tiers of S-STO-12). It does not know
which data is still read, nor where the used space is heading. An operator sets a transition rule by guesswork
("after 30 days"), and finds out that a bucket hit its quota or a pool filled up when the writes fail.

This proposal learns the habits of a deployment with **simple, explainable statistics** and turns them into
**suggestions the operator approves**:

- **Access telemetry**: per bucket and top-level prefix, the reads and writes of every day (count and bytes)
  and the time of the last read and write, kept for 35 days.
- **Usage history**: per bucket, one point per day of the size the scanner computed, and one point per day of
  the raw capacity of the drives, kept for 90 days.
- **Tiering suggestions**: a large prefix nobody read for 30 days, not already covered by a transition rule,
  is a candidate for a remote tier; a transition rule whose prefix is still read is flagged as moving hot data.
- **Forecasts**: a linear fit over the daily points tells when a bucket reaches its quota and when the drives
  fill up, with the quality of the fit.

Nothing acts on its own: the console shows the suggestions and the forecasts, and a suggestion becomes a
lifecycle rule only when the operator creates it.

## 2. Goals and non-goals

Goals:

- Advisory only, never in the path of a request: a failure of the insights never fails an S3 call.
- Deterministic and explainable: every suggestion states the numbers it comes from (size, days without
  reads, reads in the window).
- Cheap: counters in memory, a few small documents in the system store per flush, no new dependency.
- Private: object keys never leave the node; only bucket names and top-level prefixes (already in
  `usage.json`) are stored.
- Same behaviour in every deployment mode (SNSD, SNMD, cluster).

Non-goals:

- A trained model. Exponentially weighted averages, seasonality or an isolation forest come only if the
  statistics prove insufficient (phase 2).
- Automatic actions: no rule is created, changed or removed without the operator.
- Per-object access times: the S3 `x-amz-` access time does not exist, and storing one per read would cost a
  metadata write per GET.

## 3. Access telemetry

### 3.1 What is counted

A decorator of the object layer (`insights.WrapObjects`) records, for the reads and writes of the APIs:

| Call | Recorded as |
|------|-------------|
| `GetObject` (also ranges) | a read of the served length; a version whose data is in a remote tier is also counted as a tier read |
| `PutObject`, `CopyObject` (destination) | a write of the object size |
| `CompleteMultipartUpload` | a write of the object size |
| `CopyObject` (source) | a read of the object size |

It sits where the quota sits: the APIs write through it, while the scanner, the healing and the lifecycle
use the bare layer, so that their walks and transitions are not mistaken for use. The cache of the
distributions sits above a second instance sharing the same recorder: a read served from the cache is a read
of the data like any other, and a cache miss is not counted twice.

A key is recorded under its top-level prefix, the same breakdown as the scanner (`photos/2025/a.jpg` →
`photos/`, `a.jpg` → `""`). At most 64 prefixes per bucket are tracked; the others are counted under the
reserved prefix `*`, so the bucket total stays right. Only the calls that succeed are recorded, so the buckets
are the existing ones.

### 3.2 Storage

Every node keeps its counters in memory and flushes the dirty buckets every 15 minutes to its own document
`insights/access/<bucket>/<node>` of the system store (the node is the hex FNV-64 of its ID, since node
IDs hold `:`). Per-node documents need no read-modify-write between nodes; the report merges them (sums of
the counters, maximum of the times).

A document holds, per prefix, the time of the last read and write, when the node first saw the prefix, and
the daily counters of the last 35 days with activity (`[day, reads, readBytes, writes, writeBytes,
tierReads, tierReadBytes]`). With 64 prefixes it stays under about 90 KiB in the worst case; a typical bucket
is a few KiB.

A node that stops counting (removed, or the feature disabled) leaves documents whose days age out of the
window; they are ignored once older than the retention, and removed by the leader.

## 4. Usage history

The leader samples once an hour:

- the data usage of the scanner (`scanner.Usage`): the size and the objects of every bucket, into
  `insights/usage/<bucket>` (one point per day, the last sample of the day wins, 90 days);
- the raw capacity of the drives (the sum of `Used` and `Total` of the drives of every node), into
  `insights/capacity`; no point when a drive does not answer, so that an outage does not look like a shrink.

The same round removes the telemetry documents no node updated within 35 days and the history of the buckets
deleted for longer than 90 days.

No point is written before the first scanner cycle, nor for a day without a sample: the fit uses the days
it has.

## 5. Suggestions and forecasts

All rules are pure functions of the documents, the lifecycle configurations of the buckets and the clock,
tested with fixed inputs.

### 5.1 Cold prefix → transition

A prefix is suggested for a transition when:

- it is not the root of the bucket (a rule without prefix filter would move the whole bucket);
- it holds at least `MinColdBytes` (default 1 GiB) according to the scanner;
- the telemetry has watched it for at least `ColdAfter` (default 30 days) since the telemetry started, the
  bucket was created and the prefix was first used, whichever is last — a new deployment, bucket or prefix is
  never called cold;
- a prefix without telemetry of its own counts as unread only when the overflow prefix `*` of its bucket was
  not read either;
- no node recorded a read of it in the last `ColdAfter` days;
- no enabled transition rule of the bucket already covers it (a rule whose prefix filter is a prefix of it,
  without tag or size filters).

The suggestion names the bucket, the prefix, the size, the last read (or "never seen read"), the tiers
available (none: the console says to add one first) and the rule it proposes: `Transition` after
`ColdAfter` days to the tier, filter on the prefix. The prefix `*`, the buckets with Object Lock and the
buckets whose lifecycle can no longer be read are never suggested (a locked version may still be transitioned, but the operator of a compliance bucket
should decide without prompting).

### 5.2 Hot data under a transition rule

An enabled transition rule (current or noncurrent versions) whose prefix filter covers prefixes whose
transitioned versions were read at least `HotReads` times (default 100) in the last 7 days is flagged: those
reads come back from the remote tier, slower and possibly billed by the provider. Counting the tier reads
only (not every read of the prefix) keeps the recent, not yet transitioned objects of a rule out of it.

### 5.3 Forecasts

For a series of daily points (bucket size, used capacity) the forecast fits a least-squares line over the
last 30 days, with at least 7 points:

- `slope` in bytes per day, `r2` the coefficient of determination;
- the day the line reaches the limit (the bucket quota, the capacity), reported when the slope is positive
  and that day is within 365 days;
- the confidence is `high` with r² ≥ 0.8 and 14 points, `medium` with r² ≥ 0.5, `low` otherwise.

A bucket without quota gets the growth only; the capacity forecast uses the raw bytes (the erasure parity
included), so it matches what the drives report.

## 6. Interfaces

- Server: `internal/service/insights` (`Recorder`, `WrapObjects`, `Service` with `Report` and the runner of
  the flush and of the sampling), composed in `internal/app` like the quota decorator.
- Admin API: `GET /api/v1/insights` (`admin:DataUsageInfo`, the permission of the data usage, since the
  report shows the same buckets and prefixes) returns the report: `suggestions`, `forecasts`, the
  `activity` of the prefixes over the last 30 days (reads, writes, last read; the 500 most read) and the
  `since` of the telemetry. It is computed at most once a minute; 501 when the insights are disabled.
- Console: the "Insights" page of the monitoring section (D-MON-04): the suggestions with their numbers
  and a "Create rule" action opening the lifecycle editor of the bucket with the rule filled in, and the
  forecasts.
- Configuration: `NEXO_INSIGHTS=false` (`--insights=false`) disables the recorder and the sampling (on by
  default); the thresholds are options of the service.

## 7. Risks

- **A read path outside the object layer.** Every read of data goes through `object.Service`; a future
  path that bypasses it would make data look cold. The suggestions are advisory, and the hot-data check
  (§5.2) catches the opposite mistake after the fact.
- **Clock skew in a cluster.** Days are UTC days of the node that recorded; a skew of seconds moves at most
  a few reads across midnight.
- **Lost counters.** A node that crashes loses at most the last 15 minutes of its counters: the
  statistics tolerate it, nothing depends on exact counts.

## 8. Work items

Phase 1 (this change):

1. `internal/service/insights`: recorder, object decorator, documents, merge, rules, forecasts, runner.
2. Composition, `NEXO_INSIGHTS`, Admin API route and Go client, console page (en/it), user documentation.

Not in phase 1: a `nexoctl` command (the Go client and the Admin API serve scripts meanwhile).

Phase 2 (deferred):

- Seasonality of the load (hourly, weekly) to schedule the scanner and the healing in the quiet hours.
- Anomalies of the access keys and of the share links (a key reading 100× its usual volume).
- Optional automation of an approved suggestion.
