package insights

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/r3n3r0/nexo/internal/service/ilm"
	"github.com/r3n3r0/nexo/internal/service/scanner"
)

// maxForecasts bounds the bucket forecasts of a report: the buckets that
// reach their quota first, then those that grow the most.
const maxForecasts = 100

// point is a day of the usage history: the day, the value (bytes) and the
// objects (0 for the capacity).
type point [3]uint64

// usageDoc is the usage history of a bucket (insights/usage/<bucket>) or
// of the drives (insights/capacity, Total is the capacity of the last
// sample).
type usageDoc struct {
	Points []point `json:"points"`
	Total  uint64  `json:"total,omitempty"`
}

// put sets the point of a day (the last sample of a day wins) and drops
// the days before firstDay.
func (d *usageDoc) put(p point, firstDay uint64) {
	i, found := slices.BinarySearchFunc(d.Points, p[0], func(q point, day uint64) int { return cmp.Compare(q[0], day) })
	if found {
		d.Points[i] = p
	} else {
		d.Points = slices.Insert(d.Points, i, p)
	}
	j := 0
	for j < len(d.Points) && d.Points[j][0] < firstDay {
		j++
	}
	d.Points = d.Points[j:]
}

// maxActivity bounds the activity of a report.
const maxActivity = 500

// prefixStats is the telemetry of a prefix merged over the nodes.
type prefixStats struct {
	since     time.Time
	lastRead  time.Time
	lastWrite time.Time
	// counts are the counters since the first day of the activity
	// window.
	counts [nCounters]uint64
	// tierReads and tierReadBytes are the reads of transitioned versions
	// since the first day of the hot window.
	tierReads     uint64
	tierReadBytes uint64
}

// mergeAccess merges the documents of the nodes of a bucket: the counters
// from activityFrom, the reads of transitioned versions from hotFrom.
func mergeAccess(docs []*accessDoc, activityFrom, hotFrom uint64) map[string]*prefixStats {
	out := map[string]*prefixStats{}
	for _, d := range docs {
		for name, p := range d.Prefixes {
			s := out[name]
			if s == nil {
				s = &prefixStats{}
				out[name] = s
			}
			s.since = earliest(s.since, p.Since)
			s.lastRead = latest(s.lastRead, p.LastRead)
			s.lastWrite = latest(s.lastWrite, p.LastWrite)
			for _, day := range p.Days {
				if day[0] >= activityFrom {
					for i := range s.counts {
						s.counts[i] += day[1+i]
					}
				}
				if day[0] >= hotFrom {
					s.tierReads += day[1+cTierReads]
					s.tierReadBytes += day[1+cTierReadBytes]
				}
			}
		}
	}
	return out
}

// bucketInput is what the analysis knows about a bucket.
type bucketInput struct {
	usage      scanner.BucketUsage
	access     map[string]*prefixStats
	lifecycle  *ilm.Configuration
	objectLock bool
	// unknownRules reports a lifecycle that could not be read.
	unknownRules bool
	quota        uint64
	// created is when the bucket was created.
	created time.Time
	history []point
}

// analysis computes a report from its inputs; it does no I/O.
type analysis struct {
	now   time.Time
	opts  options
	since time.Time
	tiers []string
	// buckets are keyed by name; capacity is the history of the drives.
	buckets  map[string]*bucketInput
	capacity usageDoc
}

func (a *analysis) report() Report {
	r := Report{GeneratedAt: a.now, Since: a.since, ColdAfterDays: a.opts.coldAfter, Tiers: a.tiers,
		Suggestions: []Suggestion{}, Forecasts: []Forecast{}, Activity: []Activity{}}
	if r.Tiers == nil {
		r.Tiers = []string{}
	}
	names := make([]string, 0, len(a.buckets))
	for name := range a.buckets {
		names = append(names, name)
	}
	slices.Sort(names)
	var buckets []Forecast
	for _, name := range names {
		b := a.buckets[name]
		r.Suggestions = append(r.Suggestions, a.cold(name, b)...)
		r.Suggestions = append(r.Suggestions, a.hot(name, b)...)
		for prefix, st := range b.access {
			r.Activity = append(r.Activity, Activity{Bucket: name, Prefix: prefix, Size: b.usage.Prefixes[prefix].Size,
				Reads: st.counts[cReads], ReadBytes: st.counts[cReadBytes], Writes: st.counts[cWrites], WriteBytes: st.counts[cWriteBytes],
				LastRead: st.lastRead, LastWrite: st.lastWrite})
		}
		if f, ok := a.forecast(b.history, b.quota); ok {
			f.Kind, f.Bucket = ForecastBucket, name
			buckets = append(buckets, f)
		}
	}
	slices.SortStableFunc(buckets, func(x, y Forecast) int {
		switch {
		case !x.ReachesLimitAt.IsZero() && !y.ReachesLimitAt.IsZero():
			return x.ReachesLimitAt.Compare(y.ReachesLimitAt)
		case !x.ReachesLimitAt.IsZero():
			return -1
		case !y.ReachesLimitAt.IsZero():
			return 1
		}
		return cmp.Compare(y.SlopePerDay, x.SlopePerDay)
	})
	if f, ok := a.forecast(a.capacity.Points, a.capacity.Total); ok {
		f.Kind = ForecastCapacity
		r.Forecasts = append(r.Forecasts, f)
	}
	if len(buckets) > maxForecasts {
		buckets = buckets[:maxForecasts]
	}
	r.Forecasts = append(r.Forecasts, buckets...)
	slices.SortFunc(r.Activity, func(x, y Activity) int {
		if c := cmp.Compare(y.Reads, x.Reads); c != 0 {
			return c
		}
		if c := strings.Compare(x.Bucket, y.Bucket); c != 0 {
			return c
		}
		return strings.Compare(x.Prefix, y.Prefix)
	})
	if len(r.Activity) > maxActivity {
		r.Activity = r.Activity[:maxActivity]
	}
	return r
}

// cold suggests a transition for the large prefixes of a bucket nobody
// read for coldAfter days (docs/proposals/insights.md §5.1).
func (a *analysis) cold(bucket string, b *bucketInput) []Suggestion {
	coldFor := time.Duration(a.opts.coldAfter) * 24 * time.Hour
	if b.objectLock || b.unknownRules || a.since.IsZero() || a.now.Sub(a.since) < coldFor {
		return nil
	}
	// A bucket with more prefixes than the telemetry tracks: an untracked
	// prefix may be read under OtherPrefix.
	other := b.access[OtherPrefix]
	unknownUntracked := other != nil && a.now.Sub(other.lastRead) < coldFor
	var out []Suggestion
	for prefix, counts := range b.usage.Prefixes {
		// The root of a bucket has no prefix filter of its own: a rule
		// on "" would move the whole bucket.
		if prefix == "" || counts.Size < a.opts.minColdBytes {
			continue
		}
		s := b.access[prefix]
		if s == nil && unknownUntracked {
			continue
		}
		// Watched long enough: since the telemetry started, the bucket
		// was created and the prefix was first used, whichever is last.
		watched := latest(a.since, b.created)
		var lastRead time.Time
		if s != nil {
			watched, lastRead = latest(watched, s.since), s.lastRead
		}
		if a.now.Sub(watched) < coldFor || (!lastRead.IsZero() && a.now.Sub(lastRead) < coldFor) {
			continue
		}
		if coveredByTransition(b.lifecycle, prefix) {
			continue
		}
		out = append(out, Suggestion{Kind: KindTransition, Bucket: bucket, Prefix: prefix, Size: counts.Size,
			Objects: counts.Objects + counts.Versions, LastRead: lastRead, WatchedSince: watched, Days: a.opts.coldAfter})
	}
	slices.SortFunc(out, func(x, y Suggestion) int {
		if c := cmp.Compare(y.Size, x.Size); c != 0 {
			return c
		}
		return strings.Compare(x.Prefix, y.Prefix)
	})
	return out
}

// coveredByTransition reports an enabled rule that transitions the
// current versions of every key of prefix: its prefix filter is a prefix
// of it, without tag or size filter.
func coveredByTransition(cfg *ilm.Configuration, prefix string) bool {
	if cfg == nil {
		return false
	}
	for _, rule := range cfg.Rules {
		if !rule.Enabled || len(rule.Transitions) == 0 || len(rule.Filter.Tags) > 0 ||
			rule.Filter.SizeGreaterThan != nil || rule.Filter.SizeLessThan != nil {
			continue
		}
		if strings.HasPrefix(prefix, rule.Filter.Prefix) {
			return true
		}
	}
	return false
}

// hot flags the transition rules whose transitioned versions are still
// read (docs/proposals/insights.md §5.2).
func (a *analysis) hot(bucket string, b *bucketInput) []Suggestion {
	if b.lifecycle == nil {
		return nil
	}
	var out []Suggestion
	for _, rule := range b.lifecycle.Rules {
		if !rule.Enabled || (len(rule.Transitions) == 0 && len(rule.NoncurrentTransitions) == 0) {
			continue
		}
		var reads, bytes, size, objects uint64
		for prefix, s := range b.access {
			if matchesRule(prefix, rule.Filter.Prefix) {
				reads += s.tierReads
				bytes += s.tierReadBytes
			}
		}
		if reads < a.opts.hotReads {
			continue
		}
		for prefix, c := range b.usage.Prefixes {
			if matchesRule(prefix, rule.Filter.Prefix) {
				size += c.Size
				objects += c.Objects + c.Versions
			}
		}
		class := ""
		if len(rule.Transitions) > 0 {
			class = rule.Transitions[0].StorageClass
		} else {
			class = rule.NoncurrentTransitions[0].StorageClass
		}
		out = append(out, Suggestion{Kind: KindHotTransition, Bucket: bucket, Prefix: rule.Filter.Prefix, Size: size,
			Objects: objects, Reads: reads, ReadBytes: bytes, RuleID: rule.ID, StorageClass: class})
	}
	return out
}

// matchesRule reports whether the reads counted under a top-level prefix
// may be of keys a rule with filter prefix selects: the top-level prefix
// starts with the filter, or the filter starts within it ("photos/2025/"
// under "photos/"). OtherPrefix matches every filter.
func matchesRule(prefix, filter string) bool {
	if prefix == OtherPrefix {
		return true
	}
	if strings.HasPrefix(prefix, filter) {
		return true
	}
	return prefix != "" && strings.HasPrefix(filter, prefix)
}

// forecast fits a line over the last fitDays points (at least
// minFitPoints) and tells when it reaches limit (docs/proposals/insights.md
// §5.3).
func (a *analysis) forecast(points []point, limit uint64) (Forecast, bool) {
	today := dayOf(a.now)
	first := uint64(0)
	if today >= uint64(a.opts.fitDays) {
		first = today - uint64(a.opts.fitDays) + 1
	}
	var xs, ys []float64
	for _, p := range points {
		if p[0] >= first && p[0] <= today {
			xs = append(xs, float64(p[0]))
			ys = append(ys, float64(p[1]))
		}
	}
	if len(xs) < a.opts.minFitPoints {
		return Forecast{}, false
	}
	slope, intercept, r2 := fit(xs, ys)
	current := ys[len(ys)-1]
	f := Forecast{Current: uint64(current), Limit: limit, SlopePerDay: slope, R2: r2, Points: len(xs)}
	switch {
	case r2 >= 0.8 && len(xs) >= 14:
		f.Confidence = ConfidenceHigh
	case r2 >= 0.5:
		f.Confidence = ConfidenceMedium
	default:
		f.Confidence = ConfidenceLow
	}
	if limit == 0 {
		return f, true
	}
	if current >= float64(limit) {
		f.ReachesLimitAt = a.now
		return f, true
	}
	if slope <= 0 {
		return f, true
	}
	day := (float64(limit) - intercept) / slope
	horizon := float64(today) + float64(a.opts.horizonDays)
	if day <= horizon {
		at := startOf(uint64(math.Max(day, float64(today))))
		if at.Before(a.now) {
			at = a.now
		}
		f.ReachesLimitAt = at
	}
	return f, true
}

// fit is the least-squares line y = slope*x + intercept and its
// coefficient of determination (1 for a flat series, which it fits
// exactly).
func fit(xs, ys []float64) (slope, intercept, r2 float64) {
	n := float64(len(xs))
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= n
	my /= n
	var sxx, sxy, syy float64
	for i := range xs {
		dx, dy := xs[i]-mx, ys[i]-my
		sxx += dx * dx
		sxy += dx * dy
		syy += dy * dy
	}
	if sxx == 0 {
		return 0, my, 1
	}
	slope = sxy / sxx
	intercept = my - slope*mx
	if syy == 0 {
		return slope, intercept, 1
	}
	return slope, intercept, (sxy * sxy) / (sxx * syy)
}
