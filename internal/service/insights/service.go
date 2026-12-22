// Package insights learns the habits of a deployment with simple,
// explainable statistics and turns them into suggestions the operator
// approves (docs/proposals/insights.md, D-MON-04):
//
//   - the access telemetry: the reads and writes of the APIs, counted per
//     bucket and top-level prefix and per day by a decorator of the object
//     layer (WrapObjects), flushed by every node to its own document of the
//     system store (insights/access/<bucket>/<node>);
//   - the usage history: one point per day of the size of every bucket (the
//     scanner) and of the raw capacity of the drives, sampled by the leader
//     (insights/usage/<bucket>, insights/capacity);
//   - the report: the large prefixes nobody read for a while that no
//     transition rule covers (a transition to a remote tier is suggested),
//     the transition rules whose data is still read, and the linear
//     forecast of the day a bucket reaches its quota and the drives fill
//     up.
//
// Nothing acts on its own, and nothing is in the path of a request: the
// recorder only adds to counters in memory, and a failure of the flush or
// of the sampling is logged and retried at the next round.
package insights

import (
	"context"
	"log/slog"
	"time"

	"github.com/r3n3r0/nexo/internal/clock"
	"github.com/r3n3r0/nexo/internal/lifecycle"
	"github.com/r3n3r0/nexo/internal/service/bucket"
	"github.com/r3n3r0/nexo/internal/service/cluster"
	"github.com/r3n3r0/nexo/internal/service/ilm"
	"github.com/r3n3r0/nexo/internal/service/scanner"
	"github.com/r3n3r0/nexo/internal/service/sysstore"
)

// Recorder counts the reads and writes of the APIs. The calls only update
// counters in memory: they never block on I/O nor fail.
type Recorder interface {
	// RecordRead records a read of n bytes of key in bucket; tiered
	// reports a version read back from a remote tier.
	RecordRead(bucket, key string, n int64, tiered bool)
	// RecordWrite records a write of n bytes to key in bucket.
	RecordWrite(bucket, key string, n int64)
}

// Service records the telemetry of this node, samples the usage history
// on the leader and computes the report. Start runs the periodic flush of
// the counters and the sampling of the leader; Stop flushes once more.
type Service interface {
	lifecycle.Runner
	Recorder
	// Report merges the telemetry of every node with the usage history
	// and the lifecycle of the buckets into the suggestions and the
	// forecasts.
	Report(ctx context.Context) (Report, error)
	// Flush writes the counters of this node to the system store now.
	Flush(ctx context.Context) error
	// Sample records the points of today of the usage history now (what
	// the leader does every hour), and removes the telemetry documents
	// older than the retention. It fails with domain.ErrNotFound before
	// the first cycle of the scanner.
	Sample(ctx context.Context) error
}

// UsageSource provides the data usage of the last scanner cycle
// (scanner.Service implements it).
type UsageSource interface {
	Usage(ctx context.Context) (scanner.Usage, error)
}

// CapacitySource provides the raw bytes used and the raw capacity of the
// drives of the deployment; a zero total means unknown (no sample).
type CapacitySource interface {
	Capacity(ctx context.Context) (used, total uint64, err error)
}

// BucketSettings provides the lifecycle, the Object Lock and the quota of
// a bucket (bucket.MetadataStore implements it).
type BucketSettings interface {
	Load(ctx context.Context, bucket string) (*bucket.Metadata, error)
}

// LifecycleParser decodes the lifecycle document of a bucket (ilm.Service
// implements it).
type LifecycleParser interface {
	Parse(ctx context.Context, doc []byte) (*ilm.Configuration, error)
}

// TierLister lists the remote tiers a transition may name.
type TierLister interface {
	TierNames(ctx context.Context) ([]string, error)
}

// Deps are the dependencies of the service.
type Deps struct {
	// Docs keeps the telemetry and the usage history (required).
	Docs sysstore.Store
	// NodeID names this node: its telemetry document is named after it
	// (required).
	NodeID string
	// Leader elects the node that samples the usage history; without one
	// this node samples.
	Leader cluster.Leader
	// Usage, Capacity, Buckets, Lifecycle and Tiers feed the sampling and
	// the report; a missing one leaves its part out.
	Usage     UsageSource
	Capacity  CapacitySource
	Buckets   BucketSettings
	Lifecycle LifecycleParser
	Tiers     TierLister
	Clock     clock.Clock
	Logger    *slog.Logger
}

// Suggestion kinds.
const (
	// KindTransition: a cold prefix no transition rule covers.
	KindTransition = "transition"
	// KindHotTransition: a transition rule whose data is still read.
	KindHotTransition = "hot-transition"
)

// Forecast kinds.
const (
	// ForecastBucket is the growth of a bucket (toward its quota, if any).
	ForecastBucket = "bucket"
	// ForecastCapacity is the raw used space of the drives toward their
	// capacity.
	ForecastCapacity = "capacity"
)

// Confidence of a forecast.
const (
	ConfidenceHigh   = "high"
	ConfidenceMedium = "medium"
	ConfidenceLow    = "low"
)

// Report is the outcome of the analysis.
type Report struct {
	GeneratedAt time.Time `json:"generatedAt"`
	// Since is when the telemetry started (zero when none was recorded
	// yet): no prefix is called cold before ColdAfter has passed since.
	Since time.Time `json:"since,omitzero"`
	// ColdAfterDays is the threshold of the cold prefixes.
	ColdAfterDays int `json:"coldAfterDays"`
	// Tiers are the remote tiers a transition may name.
	Tiers       []string     `json:"tiers"`
	Suggestions []Suggestion `json:"suggestions"`
	Forecasts   []Forecast   `json:"forecasts"`
	// Activity is what the telemetry learned of every prefix it saw, the
	// most read first (at most 500).
	Activity []Activity `json:"activity"`
}

// Activity is the use of a top-level prefix of a bucket (OtherPrefix for
// the prefixes beyond the limit) over the last ColdAfterDays days, summed
// over the nodes.
type Activity struct {
	Bucket string `json:"bucket"`
	Prefix string `json:"prefix"`
	// Size is the scanner usage of the prefix (0 for OtherPrefix).
	Size       uint64    `json:"size"`
	Reads      uint64    `json:"reads"`
	ReadBytes  uint64    `json:"readBytes"`
	Writes     uint64    `json:"writes"`
	WriteBytes uint64    `json:"writeBytes"`
	LastRead   time.Time `json:"lastRead,omitzero"`
	LastWrite  time.Time `json:"lastWrite,omitzero"`
}

// Suggestion is a change of the lifecycle of a bucket the numbers point
// to.
type Suggestion struct {
	// Kind is KindTransition or KindHotTransition.
	Kind   string `json:"kind"`
	Bucket string `json:"bucket"`
	// Prefix is the top-level prefix ("" for the root of the bucket) of a
	// transition, the prefix filter of the rule of a hot transition.
	Prefix string `json:"prefix"`
	// Size and Objects are the scanner usage of the prefix.
	Size    uint64 `json:"size"`
	Objects uint64 `json:"objects"`
	// LastRead is the last read seen (zero: none since WatchedSince).
	LastRead time.Time `json:"lastRead,omitzero"`
	// WatchedSince is when the watch of the prefix started: the start of
	// the telemetry, the creation of the bucket or the first use of the
	// prefix, whichever is last.
	WatchedSince time.Time `json:"watchedSince,omitzero"`
	// Reads and ReadBytes count the reads of transitioned versions of
	// the last 7 days (a hot transition).
	Reads     uint64 `json:"reads,omitempty"`
	ReadBytes uint64 `json:"readBytes,omitempty"`
	// RuleID names the rule of a hot transition.
	RuleID string `json:"ruleId,omitempty"`
	// StorageClass is the tier of the rule of a hot transition.
	StorageClass string `json:"storageClass,omitempty"`
	// Days is the age of the transition a KindTransition proposes.
	Days int `json:"days,omitempty"`
}

// Forecast is the linear trend of a series of daily points.
type Forecast struct {
	// Kind is ForecastBucket or ForecastCapacity.
	Kind   string `json:"kind"`
	Bucket string `json:"bucket,omitempty"`
	// Current is the last point, Limit the quota or the capacity (0 when
	// none).
	Current uint64 `json:"current"`
	Limit   uint64 `json:"limit,omitempty"`
	// SlopePerDay is the growth in bytes per day, R2 the coefficient of
	// determination of the fit over Points days.
	SlopePerDay float64 `json:"slopePerDay"`
	R2          float64 `json:"r2"`
	Points      int     `json:"points"`
	// ReachesLimitAt is when the line reaches Limit, zero when it does
	// not within a year (no limit, a flat or shrinking series).
	ReachesLimitAt time.Time `json:"reachesLimitAt,omitzero"`
	Confidence     string    `json:"confidence"`
}
