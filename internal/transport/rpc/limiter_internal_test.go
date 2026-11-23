package rpc

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestRemoteKey(t *testing.T) {
	for addr, want := range map[string]string{
		"192.0.2.7:9000":                   "192.0.2.7",
		"[2001:db8:1:2:aaaa::1]:9000":      "2001:db8:1:2::/64",
		"[2001:db8:1:2:bbbb::9]:9000":      "2001:db8:1:2::/64",
		"[2001:db8:1:3::1]:9000":           "2001:db8:1:3::/64",
		"[::ffff:192.0.2.7]:9000":          "192.0.2.7",
		"[fe80::1%eth0]:9000":              "fe80::/64",
		"not-an-address":                   "not-an-address",
		"[2001:db8:1:2:cccc::2%zone]:9000": "2001:db8:1:2::/64",
	} {
		assert.Equal(t, want, remoteKey(addr), addr)
	}
}

// TestFailureLimiterIPv6Network: the addresses of one IPv6 /64 share one
// allowance (regression: each address had its own).
func TestFailureLimiterIPv6Network(t *testing.T) {
	l := newFailureLimiter(3, time.Hour)
	now := time.Now()
	for i := range 3 {
		remote := remoteKey(fmt.Sprintf("[2001:db8::%x]:9000", i+1))
		assert.True(t, l.allow(remote, now))
		l.failed(remote, now)
	}
	assert.False(t, l.allow(remoteKey("[2001:db8::ffff]:9000"), now), "the /64 is throttled")
	assert.True(t, l.allow(remoteKey("[2001:db8:0:1::1]:9000"), now), "another /64 is not")
}

// TestFailureLimiterGlobalBudget: failures from many remotes spend a
// global allowance; then only the remotes that authenticated recently are
// verified, until it refills (regression: rotating addresses bought 20
// attempts each).
func TestFailureLimiterGlobalBudget(t *testing.T) {
	l := newFailureLimiter(2, time.Second)
	now := time.Now()
	l.succeeded("192.0.2.1", now)
	for i := range 2 * globalFailFactor {
		remote := fmt.Sprintf("198.51.100.%d", i)
		assert.True(t, l.allow(remote, now), remote)
		l.failed(remote, now)
	}
	assert.False(t, l.allow("203.0.113.1", now), "a new remote is refused once the global allowance is spent")
	assert.True(t, l.allow("192.0.2.1", now), "a node that authenticated is still verified")
	assert.True(t, l.allow("203.0.113.1", now.Add(time.Second/globalFailFactor)), "the global allowance refills")
}

// TestFailureLimiterFullTableFailsClosed: when the table is full, a
// throttled remote stays throttled and the remotes without room share one
// allowance (regression: the table was cleared, every remote starting
// afresh).
func TestFailureLimiterFullTableFailsClosed(t *testing.T) {
	l := newFailureLimiter(1, time.Hour)
	now := time.Now()
	l.failed("192.0.2.1", now)
	assert.False(t, l.allow("192.0.2.1", now))
	for i := range maxTrackedRemotes + 10 {
		l.global.tokens = float64(l.burst * globalFailFactor)
		remote := fmt.Sprintf("10.%d.%d.%d", i>>16&0xff, i>>8&0xff, i&0xff)
		if l.allow(remote, now) {
			l.failed(remote, now)
		}
	}
	assert.LessOrEqual(t, len(l.buckets), maxTrackedRemotes)
	assert.False(t, l.allow("192.0.2.1", now), "still throttled")
	assert.False(t, l.allow("203.0.113.1", now), "no room: the shared allowance is spent")
}
