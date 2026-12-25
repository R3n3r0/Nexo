package insights

import (
	"strconv"
	"testing"
	"time"
)

// BenchmarkRecord measures the cost the recorder adds to a request: 44
// concurrent clients (parallelism 4 on 11 cores) reading 64 prefixes of 10
// buckets.
func BenchmarkRecord(b *testing.B) {
	r := newRecorder(time.Now, 64)
	keys := make([]string, 640)
	for i := range keys {
		keys[i] = "p" + strconv.Itoa(i%64) + "/obj-" + strconv.Itoa(i)
	}
	b.SetParallelism(4)
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			r.record("bucket-"+strconv.Itoa(i%10), keys[i%len(keys)], 4096, opRead)
			i++
		}
	})
}
