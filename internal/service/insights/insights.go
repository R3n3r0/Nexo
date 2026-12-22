package insights

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/r3n3r0/nexo/internal/clock"
	"github.com/r3n3r0/nexo/internal/domain"
	"github.com/r3n3r0/nexo/internal/service/bucket"
	"github.com/r3n3r0/nexo/internal/service/scanner"
)

// Documents of the system store.
const (
	sincePath    = "insights/since"
	accessRoot   = "insights/access/"
	usageRoot    = "insights/usage"
	capacityPath = "insights/capacity"
)

// reportTTL is how long a report is served again: a report reads a few
// documents per bucket.
const reportTTL = time.Minute

// sinceDoc records when the telemetry of the deployment started.
type sinceDoc struct {
	Since time.Time `json:"since"`
}

type service struct {
	deps    Deps
	opts    options
	rec     *recorder
	nodeKey string

	// flushMu serializes the flushes; docs caches the documents this node
	// wrote (it is their only writer).
	flushMu sync.Mutex
	docs    map[string]*accessDoc
	since   time.Time

	reportMu sync.Mutex
	report   *Report

	runMu  sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

var _ Service = (*service)(nil)

// New returns the service. Docs and NodeID are required
// (domain.ErrInvalidArgument).
func New(deps Deps, opts ...Option) (Service, error) {
	if deps.Docs == nil || deps.NodeID == "" {
		return nil, fmt.Errorf("%w: insights require the system store and the node id", domain.ErrInvalidArgument)
	}
	if deps.Clock == nil {
		deps.Clock = clock.NewReal()
	}
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.DiscardHandler)
	}
	o := defaultOptions()
	for _, opt := range opts {
		opt(&o)
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(deps.NodeID))
	return &service{
		deps:    deps,
		opts:    o,
		rec:     newRecorder(deps.Clock.Now, o.maxPrefixes),
		nodeKey: strconv.FormatUint(h.Sum64(), 16),
		docs:    map[string]*accessDoc{},
	}, nil
}

// RecordRead implements Recorder.
func (s *service) RecordRead(bucket, key string, n int64, tiered bool) {
	op := opRead
	if tiered {
		op = opTierRead
	}
	s.rec.record(bucket, key, n, op)
}

// RecordWrite implements Recorder.
func (s *service) RecordWrite(bucket, key string, n int64) { s.rec.record(bucket, key, n, opWrite) }

// Start implements lifecycle.Runner: the flush of the counters every
// flush interval, and the sampling of the usage history every sample
// interval while this node leads.
func (s *service) Start(context.Context) error {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.cancel != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.done = cancel, make(chan struct{})
	go s.run(ctx, s.done)
	return nil
}

// stopFlushTimeout bounds the last flush of Stop.
const stopFlushTimeout = 5 * time.Second

// Stop implements lifecycle.Runner: the loop ends, then the counters are
// flushed once more, best effort: the other nodes of a cluster may be
// stopping too (no quorum), and a failure only loses the counters since
// the last flush, never the stop of the node.
func (s *service) Stop(ctx context.Context) error {
	s.runMu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.runMu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	fctx, cancelFlush := context.WithTimeout(ctx, stopFlushTimeout)
	defer cancelFlush()
	if err := s.Flush(fctx); err != nil {
		s.deps.Logger.WarnContext(ctx, "insights: last flush", "err", err)
	}
	return nil
}

func (s *service) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	flush := time.NewTicker(s.opts.flushEvery)
	defer flush.Stop()
	sample := time.NewTicker(s.opts.sampleEvery)
	defer sample.Stop()
	s.sampleIfLeader(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-flush.C:
			if err := s.Flush(ctx); err != nil && ctx.Err() == nil {
				s.deps.Logger.WarnContext(ctx, "insights: flush", "err", err)
			}
		case <-sample.C:
			s.sampleIfLeader(ctx)
		}
	}
}

func (s *service) sampleIfLeader(ctx context.Context) {
	if s.deps.Leader != nil && !s.deps.Leader.IsLeader() {
		return
	}
	if err := s.Sample(ctx); err != nil && ctx.Err() == nil && !errors.Is(err, domain.ErrNotFound) {
		s.deps.Logger.WarnContext(ctx, "insights: sample", "err", err)
	}
}

// Flush implements Service.
func (s *service) Flush(ctx context.Context) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	deltas := s.rec.take()
	if len(deltas) == 0 {
		return nil
	}
	if _, err := s.startedAt(ctx); err != nil {
		for name, d := range deltas {
			s.rec.restore(name, d)
		}
		return err
	}
	firstDay := s.firstDay(s.opts.accessDays)
	var errs []error
	for name, d := range deltas {
		if err := s.flushBucket(ctx, name, d, firstDay); err != nil {
			// The document is read again next time: the delta may have
			// been merged into the cached one.
			delete(s.docs, name)
			s.rec.restore(name, d)
			errs = append(errs, fmt.Errorf("bucket %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (s *service) flushBucket(ctx context.Context, name string, d *bucketDelta, firstDay uint64) error {
	path := accessRoot + name + "/" + s.nodeKey
	doc := s.docs[name]
	if doc == nil {
		doc = &accessDoc{Node: s.deps.NodeID}
		if err := s.get(ctx, path, doc); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
	}
	doc.merge(d, s.opts.maxPrefixes, firstDay)
	if err := s.put(ctx, path, doc); err != nil {
		return err
	}
	s.docs[name] = doc
	return nil
}

// startedAt returns when the telemetry of the deployment started,
// recording now the first time.
func (s *service) startedAt(ctx context.Context) (time.Time, error) {
	if !s.since.IsZero() {
		return s.since, nil
	}
	data, err := json.Marshal(sinceDoc{Since: s.deps.Clock.Now().UTC()})
	if err != nil {
		return time.Time{}, err
	}
	if data, err = s.deps.Docs.Create(ctx, sincePath, data); err != nil {
		return time.Time{}, err
	}
	var doc sinceDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", sincePath, err)
	}
	s.since = doc.Since
	return s.since, nil
}

// firstDay is the first day of a window of days ending today.
func (s *service) firstDay(days int) uint64 {
	today := dayOf(s.deps.Clock.Now())
	if today < uint64(days) {
		return 0
	}
	return today - uint64(days) + 1
}

// Sample implements Service.
func (s *service) Sample(ctx context.Context) error {
	if s.deps.Usage == nil {
		return nil
	}
	usage, err := s.deps.Usage.Usage(ctx)
	if err != nil {
		return err
	}
	today, firstDay := dayOf(s.deps.Clock.Now()), s.firstDay(s.opts.usageDays)
	var errs []error
	for name, b := range usage.Buckets {
		if err := s.update(ctx, usageRoot+"/"+name, point{today, b.Size, b.Objects + b.Versions}, 0, firstDay); err != nil {
			errs = append(errs, fmt.Errorf("usage of %s: %w", name, err))
		}
	}
	if s.deps.Capacity != nil {
		// A zero capacity is unknown (a drive did not answer): no point.
		if used, total, err := s.deps.Capacity.Capacity(ctx); err != nil {
			errs = append(errs, fmt.Errorf("capacity: %w", err))
		} else if total == 0 {
			s.deps.Logger.DebugContext(ctx, "insights: capacity unknown, not sampled")
		} else if err := s.update(ctx, capacityPath, point{today, used}, total, firstDay); err != nil {
			errs = append(errs, fmt.Errorf("capacity: %w", err))
		}
	}
	if err := s.cleanup(ctx, usage.Buckets); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// update sets the point of today of a usage history.
func (s *service) update(ctx context.Context, path string, p point, total, firstDay uint64) error {
	var doc usageDoc
	if err := s.get(ctx, path, &doc); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	doc.put(p, firstDay)
	if total > 0 {
		doc.Total = total
	}
	return s.put(ctx, path, &doc)
}

// cleanup removes the usage history of the buckets gone for longer than
// its retention, and the telemetry documents no node updated within its
// retention.
func (s *service) cleanup(ctx context.Context, live map[string]scanner.BucketUsage) error {
	docs, err := s.deps.Docs.List(ctx, usageRoot)
	if err != nil {
		return fmt.Errorf("list usage history: %w", err)
	}
	firstUsage := s.firstDay(s.opts.usageDays)
	names := map[string]bool{}
	for name := range live {
		names[name] = true
	}
	var errs []error
	for name, data := range docs {
		names[name] = true
		if _, ok := live[name]; ok {
			continue
		}
		var doc usageDoc
		if json.Unmarshal(data, &doc) == nil && len(doc.Points) > 0 && doc.Points[len(doc.Points)-1][0] >= firstUsage {
			continue
		}
		if err := s.deps.Docs.Delete(ctx, usageRoot+"/"+name); err != nil {
			errs = append(errs, err)
		}
	}
	before := startOf(s.firstDay(s.opts.accessDays))
	for name := range names {
		nodes, err := s.deps.Docs.List(ctx, accessRoot+name)
		if err != nil {
			errs = append(errs, fmt.Errorf("list telemetry of %s: %w", name, err))
			continue
		}
		for node, data := range nodes {
			var doc accessDoc
			if json.Unmarshal(data, &doc) == nil && !doc.stale(before) {
				continue
			}
			if err := s.deps.Docs.Delete(ctx, accessRoot+name+"/"+node); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// Report implements Service.
func (s *service) Report(ctx context.Context) (Report, error) {
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	now := s.deps.Clock.Now()
	if s.report != nil && now.Sub(s.report.GeneratedAt) < reportTTL && !now.Before(s.report.GeneratedAt) {
		return *s.report, nil
	}
	a, err := s.analysis(ctx, now)
	if err != nil {
		return Report{}, err
	}
	r := a.report()
	s.report = &r
	return r, nil
}

// analysis gathers the inputs of a report.
func (s *service) analysis(ctx context.Context, now time.Time) (*analysis, error) {
	a := &analysis{now: now, opts: s.opts, buckets: map[string]*bucketInput{}}
	var since sinceDoc
	switch err := s.get(ctx, sincePath, &since); {
	case err == nil:
		a.since = since.Since
	case !errors.Is(err, domain.ErrNotFound):
		return nil, err
	}
	if s.deps.Tiers != nil {
		tiers, err := s.deps.Tiers.TierNames(ctx)
		if err != nil {
			return nil, fmt.Errorf("tiers: %w", err)
		}
		a.tiers = tiers
	}
	if err := s.get(ctx, capacityPath, &a.capacity); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	if s.deps.Usage == nil {
		return a, nil
	}
	usage, err := s.deps.Usage.Usage(ctx)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return a, nil
	case err != nil:
		return nil, err
	}
	window := func(days int) uint64 { return dayOf(now) - min(dayOf(now), uint64(days-1)) }
	activityFrom, hotFrom := window(s.opts.coldAfter), window(s.opts.hotWindow)
	for name, u := range usage.Buckets {
		b := &bucketInput{usage: u}
		if err := s.bucketSettings(ctx, name, b); err != nil {
			if errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrBucketNotFound) {
				continue // deleted since the scanner cycle
			}
			return nil, err
		}
		nodes, err := s.deps.Docs.List(ctx, accessRoot+name)
		if err != nil {
			return nil, fmt.Errorf("telemetry of %s: %w", name, err)
		}
		docs := make([]*accessDoc, 0, len(nodes))
		for node, data := range nodes {
			var doc accessDoc
			if err := json.Unmarshal(data, &doc); err != nil {
				s.deps.Logger.WarnContext(ctx, "insights: unreadable telemetry", "bucket", name, "node", node, "err", err)
				continue
			}
			docs = append(docs, &doc)
		}
		b.access = mergeAccess(docs, activityFrom, hotFrom)
		var history usageDoc
		if err := s.get(ctx, usageRoot+"/"+name, &history); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
		b.history = history.Points
		a.buckets[name] = b
	}
	return a, nil
}

// bucketSettings loads the lifecycle, the Object Lock, the quota and the
// creation time of a bucket. A lifecycle that no longer parses (a tier
// removed meanwhile) leaves the bucket out of the cold suggestions: its
// rules are unknown.
func (s *service) bucketSettings(ctx context.Context, name string, b *bucketInput) error {
	if s.deps.Buckets == nil {
		return nil
	}
	meta, err := s.deps.Buckets.Load(ctx, name)
	if err != nil {
		return err
	}
	b.created = meta.Created
	b.objectLock = meta.ObjectLock.Enabled
	if meta.Quota.Type == bucket.QuotaHard {
		b.quota = meta.Quota.Size
	}
	if len(meta.Lifecycle) == 0 || s.deps.Lifecycle == nil {
		return nil
	}
	cfg, err := s.deps.Lifecycle.Parse(ctx, meta.Lifecycle)
	if err != nil {
		s.deps.Logger.WarnContext(ctx, "insights: lifecycle of bucket", "bucket", name, "err", err)
		b.unknownRules = true
		return nil
	}
	b.lifecycle = cfg
	return nil
}

func (s *service) get(ctx context.Context, path string, v any) error {
	data, err := s.deps.Docs.Get(ctx, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func (s *service) put(ctx context.Context, path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.deps.Docs.Put(ctx, path, data)
}
