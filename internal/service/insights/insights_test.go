package insights_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	tmock "github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/r3n3r0/nexo/internal/clock"
	"github.com/r3n3r0/nexo/internal/domain"
	"github.com/r3n3r0/nexo/internal/service/bucket"
	"github.com/r3n3r0/nexo/internal/service/cluster"
	"github.com/r3n3r0/nexo/internal/service/ilm"
	"github.com/r3n3r0/nexo/internal/service/insights"
	"github.com/r3n3r0/nexo/internal/service/lock"
	"github.com/r3n3r0/nexo/internal/service/object"
	objectmock "github.com/r3n3r0/nexo/internal/service/object/mock"
	"github.com/r3n3r0/nexo/internal/service/scanner"
	"github.com/r3n3r0/nexo/internal/service/storage"
	"github.com/r3n3r0/nexo/internal/service/sysstore"
	"github.com/r3n3r0/nexo/internal/testutil"
)

const gib = uint64(1) << 30

func newDocs(t *testing.T) sysstore.Store {
	t.Helper()
	drives := make([]storage.StorageAPI, 4)
	for i := range drives {
		drives[i] = testutil.NewLocalDriveIndex(t, "", i)
	}
	docs, err := sysstore.New(sysstore.Deps{Drives: drives, Locks: lock.NewLocal(lock.Deps{})})
	require.NoError(t, err)
	return docs
}

type usageFunc func(context.Context) (scanner.Usage, error)

func (f usageFunc) Usage(ctx context.Context) (scanner.Usage, error) { return f(ctx) }

type capacity struct{ used, total uint64 }

func (c capacity) Capacity(context.Context) (uint64, uint64, error) { return c.used, c.total, nil }

type buckets map[string]*bucket.Metadata

func (b buckets) Load(_ context.Context, name string) (*bucket.Metadata, error) {
	if m, ok := b[name]; ok {
		return m, nil
	}
	return nil, domain.ErrBucketNotFound
}

// parser decodes "transition:<prefix>:<class>" lifecycle documents.
type parser struct{}

func (parser) Parse(_ context.Context, doc []byte) (*ilm.Configuration, error) {
	f := strings.Split(string(doc), ":")
	if len(f) != 3 || f[0] != "transition" {
		return nil, domain.ErrMalformedXML
	}
	return &ilm.Configuration{Rules: []ilm.Rule{{ID: "r", Enabled: true, Filter: ilm.Filter{Prefix: f[1]},
		Transitions: []ilm.Transition{{Days: 30, StorageClass: f[2]}}}}}, nil
}

type tiers []string

func (t tiers) TierNames(context.Context) ([]string, error) { return t, nil }

type leader bool

func (l leader) Start(context.Context) error                           { return nil }
func (l leader) Stop(context.Context) error                            { return nil }
func (l leader) IsLeader() bool                                        { return bool(l) }
func (l leader) Subscribe(cluster.LeaderListener) (unsubscribe func()) { return func() {} }

// fixture is a deployment of two nodes over the same system store, with
// a scanner usage of one bucket with two large prefixes.
type fixture struct {
	clk    *clock.Fake
	docs   sysstore.Store
	usage  scanner.Usage
	meta   buckets
	n1, n2 insights.Service
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	f := &fixture{clk: clock.NewFake(start), docs: newDocs(t)}
	f.usage = scanner.Usage{LastUpdate: start, Buckets: map[string]scanner.BucketUsage{
		"media": {Counts: scanner.Counts{Objects: 30, Size: 12 * gib}, Prefixes: map[string]scanner.Counts{
			"archive/": {Objects: 10, Size: 8 * gib}, "live/": {Objects: 10, Size: 4 * gib}, "": {Objects: 10, Size: 1}}},
	}}
	f.meta = buckets{"media": {Name: "media", Created: start.Add(-time.Hour), Quota: bucket.Quota{Type: bucket.QuotaHard, Size: 20 * gib}}}
	node := func(id string) insights.Service {
		s, err := insights.New(insights.Deps{Docs: f.docs, NodeID: id, Clock: f.clk,
			Usage:    usageFunc(func(context.Context) (scanner.Usage, error) { return f.usage, nil }),
			Capacity: capacity{used: 30 * gib, total: 100 * gib}, Buckets: f.meta, Lifecycle: parser{}, Tiers: tiers{"COLD"}})
		require.NoError(t, err)
		return s
	}
	f.n1, f.n2 = node("127.0.0.1:9000"), node("127.0.0.1:9001")
	return f
}

// day advances the clock one day, reads live/ on both nodes, flushes and
// samples on the first node with the bucket grown by 100 MiB.
func (f *fixture) day(t *testing.T, ctx context.Context) {
	t.Helper()
	f.clk.Advance(24 * time.Hour)
	f.n1.RecordRead("media", "live/a.mp4", 1<<20, false)
	f.n2.RecordRead("media", "live/b.mp4", 1<<20, false)
	f.n2.RecordWrite("media", "live/c.mp4", 1<<20)
	require.NoError(t, f.n1.Flush(ctx))
	require.NoError(t, f.n2.Flush(ctx))
	b := f.usage.Buckets["media"]
	b.Size += 100 << 20
	f.usage.Buckets["media"] = b
	require.NoError(t, f.n1.Sample(ctx))
}

// TestReportOverNodes: after 35 days the prefix both nodes read stays
// out of the suggestions while the other is cold; the forecasts come from
// the daily samples; every node answers the same report.
// covers: D-MON-04
func TestReportOverNodes(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	r, err := f.n1.Report(ctx)
	require.NoError(t, err)
	assert.True(t, r.Since.IsZero(), "no telemetry yet")
	assert.Empty(t, r.Suggestions)
	assert.Empty(t, r.Forecasts)

	for range 35 {
		f.day(t, ctx)
	}
	f.clk.Advance(2 * time.Minute) // past the report cache
	r, err = f.n2.Report(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"COLD"}, r.Tiers)
	require.Len(t, r.Suggestions, 1)
	s := r.Suggestions[0]
	assert.Equal(t, insights.KindTransition, s.Kind)
	assert.Equal(t, "media", s.Bucket)
	assert.Equal(t, "archive/", s.Prefix)
	assert.Equal(t, 8*gib, s.Size)
	assert.True(t, s.LastRead.IsZero())

	// The habits of the last 30 days, summed over the nodes.
	require.Len(t, r.Activity, 1)
	a := r.Activity[0]
	assert.Equal(t, "live/", a.Prefix)
	assert.Equal(t, 4*gib, a.Size)
	assert.Equal(t, uint64(60), a.Reads)
	assert.Equal(t, uint64(60<<20), a.ReadBytes)
	assert.Equal(t, uint64(30), a.Writes)
	assert.Equal(t, f.clk.Now().Add(-2*time.Minute), a.LastRead)

	require.Len(t, r.Forecasts, 2)
	c := r.Forecasts[0]
	assert.Equal(t, insights.ForecastCapacity, c.Kind)
	assert.Equal(t, 100*gib, c.Limit)
	assert.Zero(t, c.SlopePerDay, "flat capacity")
	b := r.Forecasts[1]
	assert.Equal(t, "media", b.Bucket)
	assert.Equal(t, 20*gib, b.Limit)
	assert.InDelta(t, float64(100<<20), b.SlopePerDay, 1)
	assert.Equal(t, 30, b.Points, "the fit window")
	assert.Equal(t, insights.ConfidenceHigh, b.Confidence)
	assert.False(t, b.ReachesLimitAt.IsZero())

	// A transition rule covering archive/ removes the suggestion.
	f.meta["media"].Lifecycle = []byte("transition:arch:COLD")
	f.clk.Advance(2 * time.Minute)
	r, err = f.n1.Report(ctx)
	require.NoError(t, err)
	assert.Empty(t, r.Suggestions)
}

// TestHotTransitionOverNodes: the reads of transitioned versions recorded
// by several nodes add up to a hot transition.
// covers: D-MON-04
func TestHotTransitionOverNodes(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.meta["media"].Lifecycle = []byte("transition:live/:COLD")
	for i := range 120 {
		n := f.n1
		if i%2 == 1 {
			n = f.n2
		}
		n.RecordRead("media", "live/old.mp4", 1000, true)
	}
	require.NoError(t, f.n1.Flush(ctx))
	require.NoError(t, f.n2.Flush(ctx))
	r, err := f.n1.Report(ctx)
	require.NoError(t, err)
	require.Len(t, r.Suggestions, 1)
	assert.Equal(t, insights.KindHotTransition, r.Suggestions[0].Kind)
	assert.Equal(t, uint64(120), r.Suggestions[0].Reads)
	assert.Equal(t, uint64(120000), r.Suggestions[0].ReadBytes)
	assert.Equal(t, 4*gib, r.Suggestions[0].Size)
}

// TestSampleCleanup: the history of a bucket gone for longer than the
// retention and the telemetry nobody updated within its retention are
// removed by the sampling.
func TestSampleCleanup(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.usage.Buckets["gone"] = scanner.BucketUsage{Counts: scanner.Counts{Size: 1}}
	f.n1.RecordRead("gone", "x/1", 1, false)
	require.NoError(t, f.n1.Flush(ctx))
	require.NoError(t, f.n1.Sample(ctx))
	delete(f.usage.Buckets, "gone")

	f.clk.Advance(36 * 24 * time.Hour)
	require.NoError(t, f.n1.Sample(ctx))
	nodes, err := f.docs.List(ctx, "insights/access/gone")
	require.NoError(t, err)
	assert.Empty(t, nodes, "telemetry older than 35 days")
	_, err = f.docs.Get(ctx, "insights/usage/gone")
	require.NoError(t, err, "the history stays 90 days")

	f.clk.Advance(60 * 24 * time.Hour)
	require.NoError(t, f.n1.Sample(ctx))
	_, err = f.docs.Get(ctx, "insights/usage/gone")
	assert.ErrorIs(t, err, domain.ErrNotFound)
	_, err = f.docs.Get(ctx, "insights/usage/media")
	assert.NoError(t, err)
}

// TestRunner: Start samples at once on the leader only, Stop flushes the
// counters.
func TestRunner(t *testing.T) {
	ctx := context.Background()
	for _, lead := range []bool{true, false} {
		docs := newDocs(t)
		s, err := insights.New(insights.Deps{Docs: docs, NodeID: "n", Leader: leader(lead),
			Usage: usageFunc(func(context.Context) (scanner.Usage, error) {
				return scanner.Usage{Buckets: map[string]scanner.BucketUsage{"b": {}}}, nil
			})})
		require.NoError(t, err)
		require.NoError(t, s.Start(ctx))
		sampled := func() bool {
			_, err := docs.Get(ctx, "insights/usage/b")
			return err == nil
		}
		if lead {
			require.Eventually(t, sampled, 5*time.Second, 10*time.Millisecond, "sampled at start")
		}
		s.RecordWrite("b", "k", 1)
		require.NoError(t, s.Stop(ctx))
		nodes, err := docs.List(ctx, "insights/access/b")
		require.NoError(t, err)
		assert.Len(t, nodes, 1, "flushed by Stop")
		assert.Equal(t, lead, sampled())
	}
}

// TestSampleBeforeScanner: no history before the first cycle.
func TestSampleBeforeScanner(t *testing.T) {
	s, err := insights.New(insights.Deps{Docs: newDocs(t), NodeID: "n",
		Usage: usageFunc(func(context.Context) (scanner.Usage, error) { return scanner.Usage{}, domain.ErrNotFound })})
	require.NoError(t, err)
	assert.ErrorIs(t, s.Sample(context.Background()), domain.ErrNotFound)
	r, err := s.Report(context.Background())
	require.NoError(t, err)
	assert.Empty(t, r.Suggestions)
}

func TestNewRequiresDeps(t *testing.T) {
	_, err := insights.New(insights.Deps{NodeID: "n"})
	assert.ErrorIs(t, err, domain.ErrInvalidArgument)
	_, err = insights.New(insights.Deps{Docs: newDocs(t)})
	assert.ErrorIs(t, err, domain.ErrInvalidArgument)
}

type recorded struct {
	bucket, key string
	n           int64
	read        bool
	tiered      bool
}

type recorder struct{ calls []recorded }

func (r *recorder) RecordRead(bucket, key string, n int64, tiered bool) {
	r.calls = append(r.calls, recorded{bucket, key, n, true, tiered})
}

func (r *recorder) RecordWrite(bucket, key string, n int64) {
	r.calls = append(r.calls, recorded{bucket, key, n, false, false})
}

// TestWrapObjects: the decorator records the served reads (the
// transitioned versions apart) and the committed writes, never a failed
// call.
// covers: D-MON-04
func TestWrapObjects(t *testing.T) {
	ctx := context.Background()
	inner := objectmock.NewService(t)
	rec := &recorder{}
	objs := insights.WrapObjects(inner, rec)

	inner.EXPECT().GetObject(ctx, "b", "v/1", tmock.Anything).Return(&object.Reader{ReadCloser: io.NopCloser(strings.NewReader("")),
		Info: domain.ObjectInfo{StorageClass: "COLD"}, Length: 7}, nil).Once()
	inner.EXPECT().GetObject(ctx, "b", "v/2", tmock.Anything).Return(&object.Reader{ReadCloser: io.NopCloser(strings.NewReader("")),
		Info: domain.ObjectInfo{StorageClass: domain.StorageClassStandard}, Length: 3}, nil).Once()
	inner.EXPECT().GetObject(ctx, "b", "missing", tmock.Anything).Return(nil, domain.ErrObjectNotFound).Once()
	inner.EXPECT().PutObject(ctx, tmock.Anything).Return(domain.ObjectInfo{Size: 5}, nil).Once()
	inner.EXPECT().PutObject(ctx, tmock.Anything).Return(domain.ObjectInfo{}, domain.ErrQuotaExceeded).Once()
	inner.EXPECT().CopyObject(ctx, tmock.Anything).Return(domain.ObjectInfo{Size: 9}, nil).Once()
	inner.EXPECT().CompleteMultipartUpload(ctx, tmock.Anything).Return(domain.ObjectInfo{Size: 11}, nil).Once()
	inner.EXPECT().ListBuckets(ctx).Return(nil, nil).Once()

	_, err := objs.GetObject(ctx, "b", "v/1", object.GetObjectOptions{})
	require.NoError(t, err)
	_, err = objs.GetObject(ctx, "b", "v/2", object.GetObjectOptions{})
	require.NoError(t, err)
	_, err = objs.GetObject(ctx, "b", "missing", object.GetObjectOptions{})
	require.Error(t, err)
	_, err = objs.PutObject(ctx, object.PutObjectInput{Bucket: "b", Key: "p/1"})
	require.NoError(t, err)
	_, err = objs.PutObject(ctx, object.PutObjectInput{Bucket: "b", Key: "p/2"})
	require.True(t, errors.Is(err, domain.ErrQuotaExceeded))
	_, err = objs.CopyObject(ctx, object.CopyObjectInput{SrcBucket: "s", SrcKey: "a", DstBucket: "d", DstKey: "z"})
	require.NoError(t, err)
	_, err = objs.CompleteMultipartUpload(ctx, object.CompleteMultipartInput{Bucket: "b", Key: "m/1"})
	require.NoError(t, err)
	_, err = objs.ListBuckets(ctx)
	require.NoError(t, err)

	assert.Equal(t, []recorded{
		{"b", "v/1", 7, true, true},
		{"b", "v/2", 3, true, false},
		{"b", "p/1", 5, false, false},
		{"s", "a", 9, true, false},
		{"d", "z", 9, false, false},
		{"b", "m/1", 11, false, false},
	}, rec.calls)
	assert.Same(t, inner, insights.WrapObjects(inner, nil))
}

// failingDocs is a system store without quorum.
type failingDocs struct{ sysstore.Store }

func (failingDocs) Create(context.Context, string, []byte) ([]byte, error) {
	return nil, domain.ErrWriteQuorum
}

// TestStopWithoutQuorum: the last flush of a node whose peers are
// stopping too fails without failing the stop (regression: the stop of a
// cluster failed on the lock of insights/since).
func TestStopWithoutQuorum(t *testing.T) {
	ctx := context.Background()
	s, err := insights.New(insights.Deps{Docs: failingDocs{newDocs(t)}, NodeID: "n"})
	require.NoError(t, err)
	require.NoError(t, s.Start(ctx))
	s.RecordWrite("b", "k", 1)
	require.NoError(t, s.Stop(ctx))
	assert.ErrorIs(t, s.Flush(ctx), domain.ErrWriteQuorum, "the counters are kept for a later flush")
}
