package insights

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/r3n3r0/nexo/internal/service/ilm"
	"github.com/r3n3r0/nexo/internal/service/scanner"
)

const gib = uint64(1) << 30

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// newAnalysis watches since t0 and reports 40 days later.
func newAnalysis(buckets map[string]*bucketInput) *analysis {
	return &analysis{now: t0.Add(days(40)), opts: defaultOptions(), since: t0, tiers: []string{"COLD"}, buckets: buckets}
}

func usageOf(prefixes map[string]uint64) scanner.BucketUsage {
	u := scanner.BucketUsage{Prefixes: map[string]scanner.Counts{}}
	for p, size := range prefixes {
		u.Prefixes[p] = scanner.Counts{Objects: 10, Size: size}
		u.Size += size
	}
	return u
}

func kinds(r Report, kind string) []Suggestion {
	var out []Suggestion
	for _, s := range r.Suggestions {
		if s.Kind == kind {
			out = append(out, s)
		}
	}
	return out
}

// TestColdPrefixes: a large prefix nobody read for 30 days is suggested
// for a transition; a recent read, a small prefix, the root, a covering
// transition rule, Object Lock, a short watch or an untracked prefix of a
// bucket whose overflow is read keep it out.
// covers: D-MON-04
func TestColdPrefixes(t *testing.T) {
	now := t0.Add(days(40))
	rule := func(prefix string, tags map[string]string) *ilm.Configuration {
		return &ilm.Configuration{Rules: []ilm.Rule{{ID: "r", Enabled: true, Filter: ilm.Filter{Prefix: prefix, Tags: tags},
			Transitions: []ilm.Transition{{Days: 30, StorageClass: "COLD"}}}}}
	}
	cases := []struct {
		name  string
		b     *bucketInput
		since time.Time
		want  []string
	}{
		{"never read", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib})}, t0, []string{"logs/"}},
		{"read long ago", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}),
			access: map[string]*prefixStats{"logs/": {since: t0, lastRead: now.Add(-days(31))}}}, t0, []string{"logs/"}},
		{"read recently", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}),
			access: map[string]*prefixStats{"logs/": {since: t0, lastRead: now.Add(-days(29))}}}, t0, nil},
		{"small", &bucketInput{usage: usageOf(map[string]uint64{"logs/": gib - 1})}, t0, nil},
		{"root", &bucketInput{usage: usageOf(map[string]uint64{"": 5 * gib})}, t0, nil},
		{"covered by a rule", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}), lifecycle: rule("lo", nil)}, t0, nil},
		{"covered by a bucket-wide rule", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}), lifecycle: rule("", nil)}, t0, nil},
		{"a rule with tags does not cover", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}),
			lifecycle: rule("logs/", map[string]string{"k": "v"})}, t0, []string{"logs/"}},
		{"a deeper rule does not cover", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}), lifecycle: rule("logs/2025/", nil)}, t0, []string{"logs/"}},
		{"object lock", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}), objectLock: true}, t0, nil},
		{"unreadable lifecycle", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}), unknownRules: true}, t0, nil},
		{"watched too briefly", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib})}, now.Add(-days(29)), nil},
		{"no telemetry yet", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib})}, time.Time{}, nil},
		{"bucket created recently", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}), created: now.Add(-days(3))}, t0, nil},
		{"prefix first used recently", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}),
			access: map[string]*prefixStats{"logs/": {since: now.Add(-days(2))}}}, t0, nil},
		{"untracked prefix, overflow read", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}),
			access: map[string]*prefixStats{OtherPrefix: {since: t0, lastRead: now.Add(-time.Hour)}}}, t0, nil},
		{"untracked prefix, overflow cold", &bucketInput{usage: usageOf(map[string]uint64{"logs/": 5 * gib}),
			access: map[string]*prefixStats{OtherPrefix: {since: t0, lastRead: now.Add(-days(35))}}}, t0, []string{"logs/"}},
		{"largest first", &bucketInput{usage: usageOf(map[string]uint64{"a/": 2 * gib, "b/": 7 * gib})}, t0, []string{"b/", "a/"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newAnalysis(map[string]*bucketInput{"bkt": c.b})
			a.since = c.since
			var got []string
			for _, s := range kinds(a.report(), KindTransition) {
				got = append(got, s.Prefix)
				assert.Equal(t, "bkt", s.Bucket)
				assert.Equal(t, 30, s.Days)
				assert.Equal(t, c.b.usage.Prefixes[s.Prefix].Size, s.Size)
			}
			assert.Equal(t, c.want, got)
		})
	}
}

// TestHotTransitions: a transition rule whose transitioned versions were
// read at least 100 times over the last week is flagged with the reads
// and the usage of the prefixes it selects.
// covers: D-MON-04
func TestHotTransitions(t *testing.T) {
	cfg := &ilm.Configuration{Rules: []ilm.Rule{
		{ID: "videos", Enabled: true, Filter: ilm.Filter{Prefix: "videos/"}, Transitions: []ilm.Transition{{Days: 30, StorageClass: "COLD"}}},
		{ID: "deep", Enabled: true, Filter: ilm.Filter{Prefix: "logs/2025/"}, NoncurrentTransitions: []ilm.NoncurrentTransition{{NoncurrentDays: 1, StorageClass: "ARCHIVE"}}},
		{ID: "off", Enabled: false, Filter: ilm.Filter{Prefix: "docs/"}, Transitions: []ilm.Transition{{Days: 1, StorageClass: "COLD"}}},
		{ID: "expire", Enabled: true, Filter: ilm.Filter{Prefix: "tmp/"}, Expiration: &ilm.Expiration{Days: 1}},
	}}
	b := &bucketInput{
		usage:     usageOf(map[string]uint64{"videos/": 3 * gib, "logs/": gib, "docs/": gib, "tmp/": gib}),
		lifecycle: cfg,
		access: map[string]*prefixStats{
			"videos/": {tierReads: 150, tierReadBytes: 9 * gib},
			"logs/":   {tierReads: 99},
			"docs/":   {tierReads: 1000},
			"tmp/":    {tierReads: 1000},
		},
	}
	got := kinds(newAnalysis(map[string]*bucketInput{"bkt": b}).report(), KindHotTransition)
	require.Len(t, got, 1)
	assert.Equal(t, Suggestion{Kind: KindHotTransition, Bucket: "bkt", Prefix: "videos/", Size: 3 * gib, Objects: 10,
		Reads: 150, ReadBytes: 9 * gib, RuleID: "videos", StorageClass: "COLD"}, got[0])

	// The reads of a deeper rule are counted under its top-level prefix.
	b.access["logs/"].tierReads = 100
	got = kinds(newAnalysis(map[string]*bucketInput{"bkt": b}).report(), KindHotTransition)
	require.Len(t, got, 2, "in the order of the rules")
	assert.Equal(t, "deep", got[1].RuleID)
	assert.Equal(t, "ARCHIVE", got[1].StorageClass)
}

func series(start time.Time, values ...uint64) []point {
	out := make([]point, len(values))
	for i, v := range values {
		out[i] = point{dayOf(start) + uint64(i), v}
	}
	return out
}

// TestForecasts: a linear growth reaches the quota on the day the line
// crosses it with a high confidence; a bucket over its quota reaches it
// now; flat, shrinking or short series and a bucket without quota report
// no day; the capacity comes first, then the buckets by date.
// covers: D-MON-04
func TestForecasts(t *testing.T) {
	now := t0.Add(days(19))
	grow := make([]uint64, 20)
	for i := range grow {
		grow[i] = 100*gib + uint64(i)*gib
	}
	noisy := []uint64{10, 30, 5, 40, 12, 33, 8, 41, 15, 30}
	buckets := map[string]*bucketInput{
		"growing":  {history: series(t0, grow...), quota: 150 * gib},
		"full":     {history: series(t0, grow...), quota: 110 * gib},
		"no-quota": {history: series(t0, grow...)},
		"flat":     {history: series(t0, 5, 5, 5, 5, 5, 5, 5, 5), quota: 10},
		"short":    {history: series(t0, 1, 2, 3, 4, 5, 6), quota: 10},
		"noisy":    {history: series(t0.Add(days(10)), noisy...), quota: 1 << 40},
	}
	a := newAnalysis(buckets)
	a.now = now
	a.capacity = usageDoc{Points: series(t0, grow...), Total: 200 * gib}
	r := a.report()

	byName := map[string]Forecast{}
	for _, f := range r.Forecasts {
		byName[f.Kind+"/"+f.Bucket] = f
	}
	require.Len(t, r.Forecasts, 6)
	assert.Equal(t, ForecastCapacity, r.Forecasts[0].Kind)

	g := byName["bucket/growing"]
	assert.InDelta(t, float64(gib), g.SlopePerDay, 1)
	assert.InDelta(t, 1, g.R2, 1e-9)
	assert.Equal(t, ConfidenceHigh, g.Confidence)
	assert.Equal(t, 20, g.Points)
	assert.Equal(t, 119*gib, g.Current)
	// 150 GiB is reached 50 days after t0.
	assert.Equal(t, startOf(dayOf(t0)+50), g.ReachesLimitAt)

	assert.Equal(t, now, byName["bucket/full"].ReachesLimitAt, "already over its quota")
	assert.True(t, byName["bucket/no-quota"].ReachesLimitAt.IsZero())
	assert.Zero(t, byName["bucket/no-quota"].Limit)
	assert.True(t, byName["bucket/flat"].ReachesLimitAt.IsZero())
	assert.Equal(t, ConfidenceMedium, byName["bucket/flat"].Confidence, "an exact fit over fewer than 14 days")
	assert.NotContains(t, byName, "bucket/short", "fewer than 7 points")
	assert.Equal(t, ConfidenceLow, byName["bucket/noisy"].Confidence)
	assert.True(t, byName["bucket/noisy"].ReachesLimitAt.IsZero(), "beyond a year")
	assert.Equal(t, startOf(dayOf(t0)+100), byName["capacity/"].ReachesLimitAt)

	// The buckets that reach their quota first, then by growth.
	var order []string
	for _, f := range r.Forecasts[1:] {
		order = append(order, f.Bucket)
	}
	assert.Equal(t, []string{"full", "growing"}, order[:2])
}

// TestFit: the least-squares line of exact and flat series.
func TestFit(t *testing.T) {
	slope, intercept, r2 := fit([]float64{1, 2, 3}, []float64{3, 5, 7})
	assert.InDelta(t, 2, slope, 1e-12)
	assert.InDelta(t, 1, intercept, 1e-12)
	assert.InDelta(t, 1, r2, 1e-12)
	slope, intercept, r2 = fit([]float64{1, 2, 3}, []float64{4, 4, 4})
	assert.Zero(t, slope)
	assert.InDelta(t, 4, intercept, 1e-12)
	assert.InDelta(t, 1, r2, 1e-12)
	slope, _, r2 = fit([]float64{5, 5}, []float64{1, 2})
	assert.Zero(t, slope)
	assert.InDelta(t, 1, r2, 1e-12)
}

// TestUsageDocPut: the last sample of a day wins, the days before the
// retention go.
func TestUsageDocPut(t *testing.T) {
	var d usageDoc
	d.put(point{10, 1}, 0)
	d.put(point{12, 3}, 0)
	d.put(point{11, 2}, 0)
	d.put(point{12, 4}, 0)
	assert.Equal(t, []point{{10, 1}, {11, 2}, {12, 4}}, d.Points)
	d.put(point{13, 5}, 12)
	assert.Equal(t, []point{{12, 4}, {13, 5}}, d.Points)
}
