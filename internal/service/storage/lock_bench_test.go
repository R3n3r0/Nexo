package storage

import (
	"strconv"
	"testing"
	"time"
)

// BenchmarkLockPlacement measures the placement locks of concurrent
// writers of the keys under one prefix ("obj/0000".."obj/0999", 4 x
// GOMAXPROCS writers), each holding its locks for a commit of at least 100 µs (sleeping, as
// a writer waiting for its drive): the
// writers of different keys should not wait on each other.
func BenchmarkLockPlacement(b *testing.B) {
	s, ok := newDrive(b).(*xlStorage)
	if !ok {
		b.Fatal("not a local drive")
	}
	b.SetParallelism(4)
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			i += 7919
			unlock := s.lockPlacement("bkt", "obj/"+strconv.Itoa(i%1000))
			time.Sleep(100 * time.Microsecond)
			unlock()
		}
	})
}
