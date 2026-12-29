package insights

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/r3n3r0/nexo/internal/clock"
)

func TestTopPrefix(t *testing.T) {
	assert.Equal(t, "photos/", topPrefix("photos/2025/a.jpg"))
	assert.Equal(t, "photos/", topPrefix("photos/"))
	assert.Equal(t, "", topPrefix("a.jpg"))
	assert.Equal(t, "/", topPrefix("/x"))
}

// TestRecorder: the reads, the reads of transitioned versions and the
// writes of a prefix are counted per day; the prefixes beyond the limit
// go to OtherPrefix; take starts new deltas.
func TestRecorder(t *testing.T) {
	clk := clock.NewFake(t0)
	r := newRecorder(clk.Now, 2)
	r.record("b", "a/1", 10, opRead)
	r.record("b", "a/2", 5, opTierRead)
	r.record("b", "c/1", 7, opWrite)
	clk.Advance(days(1))
	r.record("b", "a/1", 1, opRead)
	r.record("b", "d/1", 3, opRead)
	r.record("b", "e/1", 3, opWrite)
	r.record("", "x", 1, opRead)
	r.record("b", "a/neg", -4, opRead)

	got := r.take()
	require.Len(t, got, 1)
	b := got["b"]
	require.Len(t, b.prefixes, 3)
	a := b.prefixes["a/"]
	assert.Equal(t, t0, a.first)
	assert.Equal(t, t0.Add(days(1)), a.lastRead)
	assert.True(t, a.lastWrite.IsZero())
	assert.Equal(t, [nCounters]uint64{2, 15, 0, 0, 1, 5}, *a.days[dayOf(t0)])
	assert.Equal(t, [nCounters]uint64{2, 1, 0, 0, 0, 0}, *a.days[dayOf(t0)+1])
	assert.Equal(t, [nCounters]uint64{0, 0, 1, 7, 0, 0}, *b.prefixes["c/"].days[dayOf(t0)])
	other := b.prefixes[OtherPrefix]
	assert.Equal(t, [nCounters]uint64{1, 3, 1, 3, 0, 0}, *other.days[dayOf(t0)+1])
	assert.Empty(t, r.take())
}

// TestRecorderRestore: deltas a flush could not write are merged with
// the ones recorded meanwhile.
func TestRecorderRestore(t *testing.T) {
	clk := clock.NewFake(t0)
	r := newRecorder(clk.Now, 10)
	r.record("b", "a/1", 10, opRead)
	failed := r.take()
	clk.Advance(time.Hour)
	r.record("b", "a/1", 1, opWrite)
	r.restore("b", failed["b"])
	r.restore("c", &bucketDelta{prefixes: map[string]*prefixDelta{}})
	got := r.take()
	a := got["b"].prefixes["a/"]
	assert.Equal(t, t0, a.first)
	assert.Equal(t, t0, a.lastRead)
	assert.Equal(t, t0.Add(time.Hour), a.lastWrite)
	assert.Equal(t, [nCounters]uint64{1, 10, 1, 1, 0, 0}, *a.days[dayOf(t0)])
	assert.Contains(t, got, "c")
}

// TestRecorderConcurrent: concurrent records lose nothing.
func TestRecorderConcurrent(t *testing.T) {
	r := newRecorder(clock.NewFake(t0).Now, 64)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 1000 {
				r.record("b", "p/k", 1, opRead)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, uint64(8000), r.take()["b"].prefixes["p/"].days[dayOf(t0)][cReads])
}

// TestAccessDocMerge: a delta adds to the days of the document, keeps the
// earliest first use and the latest times, sends the prefixes beyond the
// limit to OtherPrefix (the existing ones keep their place) and drops the
// days out of the retention; the document is compact JSON.
func TestAccessDocMerge(t *testing.T) {
	clk := clock.NewFake(t0)
	r := newRecorder(clk.Now, 64)
	r.record("b", "a/1", 10, opRead)
	r.record("b", "b/1", 4, opWrite)
	doc := &accessDoc{Node: "n1"}
	doc.merge(r.take()["b"], 2, 0)

	clk.Advance(days(2))
	r.record("b", "a/1", 1, opRead)
	r.record("b", "c/1", 1, opRead)
	doc.merge(r.take()["b"], 2, 0)
	require.Len(t, doc.Prefixes, 3)
	a := doc.Prefixes["a/"]
	assert.Equal(t, t0, a.Since)
	assert.Equal(t, t0.Add(days(2)), a.LastRead)
	assert.Equal(t, []dayCount{{dayOf(t0), 1, 10}, {dayOf(t0) + 2, 1, 1}}, a.Days)
	assert.Equal(t, []dayCount{{dayOf(t0) + 2, 1, 1}}, doc.Prefixes[OtherPrefix].Days)

	doc.prune(dayOf(t0) + 1)
	assert.Equal(t, []dayCount{{dayOf(t0) + 2, 1, 1}}, a.Days)
	assert.Empty(t, doc.Prefixes["b/"].Days)
	assert.Equal(t, t0, doc.Prefixes["b/"].LastWrite, "the times outlive the days")

	data, err := json.Marshal(doc)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"days":[[`)
}

// TestAccessDocStale: a document is stale once none of its prefixes was
// first seen or used since the date.
func TestAccessDocStale(t *testing.T) {
	doc := &accessDoc{Prefixes: map[string]*prefixDoc{
		"a/": {Since: t0, LastRead: t0.Add(days(1))},
		"b/": {Since: t0, LastWrite: t0.Add(days(3))},
	}}
	assert.False(t, doc.stale(t0.Add(days(2))))
	assert.True(t, doc.stale(t0.Add(days(4))))
	doc.Prefixes["c/"] = &prefixDoc{Since: t0.Add(days(5))}
	assert.False(t, doc.stale(t0.Add(days(4))))
	assert.True(t, (&accessDoc{}).stale(t0))
}

// TestMergeAccess: the documents of the nodes merge into the earliest
// first use, the latest read and the reads of transitioned versions of
// the hot window.
func TestMergeAccess(t *testing.T) {
	d := dayOf(t0)
	n1 := &accessDoc{Prefixes: map[string]*prefixDoc{"a/": {Since: t0.Add(days(1)), LastRead: t0.Add(days(9)),
		Days: []dayCount{{d + 1, 5, 50, 0, 0, 3, 30}, {d + 9, 1, 1, 0, 0, 1, 1}}}}}
	n2 := &accessDoc{Prefixes: map[string]*prefixDoc{"a/": {Since: t0, LastRead: t0.Add(days(2)),
		Days: []dayCount{{d + 8, 2, 2, 0, 0, 2, 2}}}}}
	got := mergeAccess([]*accessDoc{n1, n2}, d+1, d+3)
	assert.Equal(t, &prefixStats{since: t0, lastRead: t0.Add(days(9)), counts: [nCounters]uint64{8, 53, 0, 0, 6, 33},
		tierReads: 3, tierReadBytes: 3}, got["a/"])
	assert.Equal(t, [nCounters]uint64{3, 3, 0, 0, 3, 3}, mergeAccess([]*accessDoc{n1, n2}, d+8, d+3)["a/"].counts)
}
