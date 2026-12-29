package insights

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// OtherPrefix counts the prefixes of a bucket beyond the prefix limit.
const OtherPrefix = "*"

// Counter positions of a day of a prefix.
const (
	cReads = iota
	cReadBytes
	cWrites
	cWriteBytes
	cTierReads
	cTierReadBytes
	nCounters
)

// dayCount is one day of a prefix: the day (days since the Unix epoch,
// UTC) and the counters.
type dayCount [1 + nCounters]uint64

// prefixDoc is the telemetry of a prefix in an access document.
type prefixDoc struct {
	// Since is when the node first saw the prefix.
	Since     time.Time `json:"since"`
	LastRead  time.Time `json:"lastRead,omitzero"`
	LastWrite time.Time `json:"lastWrite,omitzero"`
	// Days are the days with activity, oldest first.
	Days []dayCount `json:"days,omitempty"`
}

// accessDoc is the telemetry of a bucket recorded by one node
// (insights/access/<bucket>/<node>).
type accessDoc struct {
	Node     string                `json:"node"`
	Prefixes map[string]*prefixDoc `json:"prefixes"`
}

// prefixDelta is what a node recorded for a prefix since its last flush.
type prefixDelta struct {
	first     time.Time
	lastRead  time.Time
	lastWrite time.Time
	days      map[uint64]*[nCounters]uint64
}

// bucketDelta is what a node recorded for a bucket since its last flush.
type bucketDelta struct {
	prefixes map[string]*prefixDelta
}

// recorder keeps the deltas of this node in memory.
type recorder struct {
	now         func() time.Time
	maxPrefixes int

	mu      sync.Mutex
	buckets map[string]*bucketDelta
}

func newRecorder(now func() time.Time, maxPrefixes int) *recorder {
	return &recorder{now: now, maxPrefixes: maxPrefixes, buckets: map[string]*bucketDelta{}}
}

// topPrefix is the top-level prefix of key, as the scanner breaks the
// usage down: up to the first "/", included ("" at the root).
func topPrefix(key string) string {
	if i := strings.IndexByte(key, '/'); i >= 0 {
		return key[:i+1]
	}
	return ""
}

// dayOf is the day of t: days since the Unix epoch, UTC.
func dayOf(t time.Time) uint64 {
	if s := t.Unix(); s > 0 {
		return uint64(s / 86400)
	}
	return 0
}

// startOf is the start of a day.
func startOf(day uint64) time.Time { return time.Unix(int64(day)*86400, 0).UTC() }

// Kinds of a recorded operation.
const (
	opWrite = iota
	opRead
	opTierRead
)

func (r *recorder) record(bucket, key string, n int64, op int) {
	if bucket == "" {
		return
	}
	if n < 0 {
		n = 0
	}
	now := r.now()
	prefix := topPrefix(key)
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.buckets[bucket]
	if b == nil {
		b = &bucketDelta{prefixes: map[string]*prefixDelta{}}
		r.buckets[bucket] = b
	}
	p := b.prefixes[prefix]
	if p == nil {
		if len(b.prefixes) >= r.maxPrefixes {
			prefix = OtherPrefix
			p = b.prefixes[prefix]
		}
		if p == nil {
			p = &prefixDelta{first: now, days: map[uint64]*[nCounters]uint64{}}
			b.prefixes[prefix] = p
		}
	}
	day := dayOf(now)
	c := p.days[day]
	if c == nil {
		c = &[nCounters]uint64{}
		p.days[day] = c
	}
	switch op {
	case opTierRead:
		c[cTierReads]++
		c[cTierReadBytes] += uint64(n)
		fallthrough
	case opRead:
		c[cReads]++
		c[cReadBytes] += uint64(n)
		p.lastRead = now
	default:
		c[cWrites]++
		c[cWriteBytes] += uint64(n)
		p.lastWrite = now
	}
}

// take returns the deltas recorded since the last call and starts new
// ones.
func (r *recorder) take() map[string]*bucketDelta {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.buckets
	r.buckets = map[string]*bucketDelta{}
	return out
}

// restore puts back deltas a flush could not write, merged with the ones
// recorded meanwhile.
func (r *recorder) restore(bucket string, d *bucketDelta) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.buckets[bucket]
	if cur == nil {
		r.buckets[bucket] = d
		return
	}
	for prefix, p := range d.prefixes {
		c := cur.prefixes[prefix]
		if c == nil {
			cur.prefixes[prefix] = p
			continue
		}
		c.first = earliest(c.first, p.first)
		c.lastRead = latest(c.lastRead, p.lastRead)
		c.lastWrite = latest(c.lastWrite, p.lastWrite)
		for day, counts := range p.days {
			if cc := c.days[day]; cc != nil {
				for i := range counts {
					cc[i] += counts[i]
				}
			} else {
				c.days[day] = counts
			}
		}
	}
}

// merge adds the delta of a bucket to the document of this node and drops
// the days before the first one kept; the prefixes beyond maxPrefixes go
// to OtherPrefix.
func (d *accessDoc) merge(delta *bucketDelta, maxPrefixes int, firstDay uint64) {
	if d.Prefixes == nil {
		d.Prefixes = map[string]*prefixDoc{}
	}
	names := make([]string, 0, len(delta.prefixes))
	for name := range delta.prefixes {
		names = append(names, name)
	}
	// The existing prefixes first, then the new ones in a stable order.
	slices.SortFunc(names, func(a, b string) int {
		_, ha := d.Prefixes[a]
		_, hb := d.Prefixes[b]
		switch {
		case ha && !hb:
			return -1
		case hb && !ha:
			return 1
		}
		return strings.Compare(a, b)
	})
	for _, name := range names {
		p := delta.prefixes[name]
		doc := d.Prefixes[name]
		if doc == nil && name != OtherPrefix && len(d.Prefixes) >= maxPrefixes {
			name = OtherPrefix
			doc = d.Prefixes[name]
		}
		if doc == nil {
			doc = &prefixDoc{Since: p.first}
			d.Prefixes[name] = doc
		}
		doc.Since = earliest(doc.Since, p.first)
		doc.LastRead = latest(doc.LastRead, p.lastRead)
		doc.LastWrite = latest(doc.LastWrite, p.lastWrite)
		for day, counts := range p.days {
			doc.add(day, counts)
		}
	}
	d.prune(firstDay)
}

// add adds the counters of a day.
func (p *prefixDoc) add(day uint64, counts *[nCounters]uint64) {
	i, found := slices.BinarySearchFunc(p.Days, day, func(c dayCount, day uint64) int {
		switch {
		case c[0] < day:
			return -1
		case c[0] > day:
			return 1
		}
		return 0
	})
	if !found {
		p.Days = slices.Insert(p.Days, i, dayCount{day})
	}
	for k, v := range counts {
		p.Days[i][1+k] += v
	}
}

// prune drops the days before firstDay. A prefix keeps its times, so that
// a prefix read long ago stays known.
func (d *accessDoc) prune(firstDay uint64) {
	for _, p := range d.Prefixes {
		i := 0
		for i < len(p.Days) && p.Days[i][0] < firstDay {
			i++
		}
		p.Days = p.Days[i:]
	}
}

// stale reports a document none of whose prefixes was used since before.
func (d *accessDoc) stale(before time.Time) bool {
	for _, p := range d.Prefixes {
		if !latest(p.LastRead, p.LastWrite).Before(before) || !p.Since.Before(before) {
			return false
		}
	}
	return true
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
