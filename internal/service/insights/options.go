package insights

import "time"

// Option configures the service.
type Option func(*options)

type options struct {
	flushEvery   time.Duration
	sampleEvery  time.Duration
	accessDays   int
	usageDays    int
	maxPrefixes  int
	coldAfter    int
	minColdBytes uint64
	hotWindow    int
	hotReads     uint64
	fitDays      int
	minFitPoints int
	horizonDays  int
}

func defaultOptions() options {
	return options{
		flushEvery:   15 * time.Minute,
		sampleEvery:  time.Hour,
		accessDays:   35,
		usageDays:    90,
		maxPrefixes:  64,
		coldAfter:    30,
		minColdBytes: 1 << 30,
		hotWindow:    7,
		hotReads:     100,
		fitDays:      30,
		minFitPoints: 7,
		horizonDays:  365,
	}
}

// WithFlushInterval sets how often a node writes its counters (default
// 15m).
func WithFlushInterval(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.flushEvery = d
		}
	}
}

// WithSampleInterval sets how often the leader samples the usage history
// (default 1h; the last sample of a day is its point).
func WithSampleInterval(d time.Duration) Option {
	return func(o *options) {
		if d > 0 {
			o.sampleEvery = d
		}
	}
}

// WithPrefixLimit bounds the prefixes tracked per bucket (default 64):
// the others are counted under OtherPrefix.
func WithPrefixLimit(n int) Option {
	return func(o *options) {
		if n > 0 {
			o.maxPrefixes = n
		}
	}
}

// WithColdAfter sets the days without reads after which a prefix is cold
// (default 30), and the age of the transition the suggestion proposes.
func WithColdAfter(days int) Option {
	return func(o *options) {
		if days > 0 {
			o.coldAfter = days
		}
	}
}

// WithMinColdSize sets the size under which a cold prefix is not worth a
// suggestion (default 1 GiB).
func WithMinColdSize(bytes uint64) Option {
	return func(o *options) { o.minColdBytes = bytes }
}

// WithHotReads sets the reads over the last week above which the data of
// a transition rule is still hot (default 100).
func WithHotReads(n uint64) Option {
	return func(o *options) {
		if n > 0 {
			o.hotReads = n
		}
	}
}
