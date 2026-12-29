package nexoadmin

import (
	"context"
	"net/http"
	"time"
)

// Kinds of an insight suggestion.
const (
	// InsightTransition: a large prefix nobody read for ColdAfterDays days
	// that no transition rule covers.
	InsightTransition = "transition"
	// InsightHotTransition: a transition rule whose transitioned versions
	// are still read.
	InsightHotTransition = "hot-transition"
)

// InsightsReport is the report of the insights of the deployment.
type InsightsReport struct {
	GeneratedAt time.Time `json:"generatedAt"`
	// Since is when the access telemetry started (zero before).
	Since         time.Time           `json:"since,omitzero"`
	ColdAfterDays int                 `json:"coldAfterDays"`
	Tiers         []string            `json:"tiers"`
	Suggestions   []InsightSuggestion `json:"suggestions"`
	Forecasts     []InsightForecast   `json:"forecasts"`
	// Activity is the use of every prefix the telemetry saw over the last
	// ColdAfterDays days, the most read first.
	Activity []InsightActivity `json:"activity"`
}

// InsightActivity is the use of a top-level prefix of a bucket ("*" for
// the prefixes beyond the ones tracked), summed over the nodes.
type InsightActivity struct {
	Bucket     string    `json:"bucket"`
	Prefix     string    `json:"prefix"`
	Size       uint64    `json:"size"`
	Reads      uint64    `json:"reads"`
	ReadBytes  uint64    `json:"readBytes"`
	Writes     uint64    `json:"writes"`
	WriteBytes uint64    `json:"writeBytes"`
	LastRead   time.Time `json:"lastRead,omitzero"`
	LastWrite  time.Time `json:"lastWrite,omitzero"`
}

// InsightSuggestion is a change of the lifecycle of a bucket.
type InsightSuggestion struct {
	Kind   string `json:"kind"`
	Bucket string `json:"bucket"`
	// Prefix is the top-level prefix of a transition, the prefix filter
	// of the rule of a hot transition.
	Prefix       string    `json:"prefix"`
	Size         uint64    `json:"size"`
	Objects      uint64    `json:"objects"`
	LastRead     time.Time `json:"lastRead,omitzero"`
	WatchedSince time.Time `json:"watchedSince,omitzero"`
	// Reads and ReadBytes are the reads of transitioned versions over
	// the last week (a hot transition).
	Reads        uint64 `json:"reads,omitempty"`
	ReadBytes    uint64 `json:"readBytes,omitempty"`
	RuleID       string `json:"ruleId,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	// Days is the age of the transition proposed.
	Days int `json:"days,omitempty"`
}

// InsightForecast is the linear trend of the raw capacity ("capacity") or
// of the size of a bucket ("bucket").
type InsightForecast struct {
	Kind        string  `json:"kind"`
	Bucket      string  `json:"bucket,omitempty"`
	Current     uint64  `json:"current"`
	Limit       uint64  `json:"limit,omitempty"`
	SlopePerDay float64 `json:"slopePerDay"`
	R2          float64 `json:"r2"`
	Points      int     `json:"points"`
	// ReachesLimitAt is when the trend reaches Limit (zero: not within a
	// year).
	ReachesLimitAt time.Time `json:"reachesLimitAt,omitzero"`
	Confidence     string    `json:"confidence"`
}

// Insights implements AdminClient.
func (c *client) Insights(ctx context.Context) (*InsightsReport, error) {
	var out InsightsReport
	if err := c.do(ctx, request{method: http.MethodGet, path: "/insights"}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
