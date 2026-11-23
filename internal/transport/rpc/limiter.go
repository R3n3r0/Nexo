package rpc

import (
	"net"
	"net/netip"
	"sync"
	"time"
)

// Defaults of the authentication failure limiter of the RPC server.
const (
	defaultFailBurst  = 20
	defaultFailRefill = 3 * time.Second
	// globalFailFactor scales the allowance of one remote to the
	// allowance of all the remotes together (burst and refill rate).
	globalFailFactor = 10
	// failLogWindow is the minimum time between two warnings about the
	// same remote address and reason.
	failLogWindow = time.Minute
	// trustWindow is how long a remote that authenticated stays exempt
	// from the global allowance.
	trustWindow = 10 * time.Minute
	// maxTrackedRemotes bounds the remote addresses the limiter tracks.
	maxTrackedRemotes = 4096
)

// failureLimiter is a token bucket of authentication failures per remote
// (an IPv4 address, an IPv6 /64): every failure takes a token, a token
// comes back every refill; a remote without tokens is refused without
// verification (an oracle on the root password that answers slowly).
// The failures of all the remotes together take from a global bucket too:
// once it is empty only the remotes that authenticated recently are
// verified, so rotating addresses does not buy more attempts. When the
// table is full the remotes it has no room for share one bucket: the
// limiter fails closed rather than forget. It also paces the warnings of
// the refusals. A legitimate node never fails its authentication: the
// limiter only ever slows a misconfigured node or an attacker.
type failureLimiter struct {
	burst  int
	refill time.Duration

	mu      sync.Mutex
	buckets map[string]*failBucket
	// global holds the failures of every remote, overflow those of the
	// remotes the table has no room for.
	global   failBucket
	overflow failBucket
	// trusted holds the remotes that authenticated, with the time.
	trusted map[string]time.Time
	logs    map[string]*logState
}

type failBucket struct {
	tokens float64
	at     time.Time
}

// refillTo refills the bucket up to now.
func (b *failBucket) refillTo(now time.Time, burst int, refill time.Duration) {
	if elapsed := now.Sub(b.at); elapsed > 0 {
		b.tokens = min(float64(burst), b.tokens+float64(elapsed)/float64(refill))
		b.at = now
	}
}

type logState struct {
	last       time.Time
	suppressed int
}

func newFailureLimiter(burst int, refill time.Duration) *failureLimiter {
	return &failureLimiter{burst: burst, refill: refill, buckets: map[string]*failBucket{},
		global: failBucket{tokens: float64(burst * globalFailFactor)}, overflow: failBucket{tokens: float64(burst)},
		trusted: map[string]time.Time{}, logs: map[string]*logState{}}
}

// level refills the bucket of remote up to now and returns it (nil when
// the remote is not tracked).
func (l *failureLimiter) level(remote string, now time.Time) *failBucket {
	b := l.buckets[remote]
	if b == nil {
		return nil
	}
	b.refillTo(now, l.burst, l.refill)
	return b
}

// shared refills the global and the overflow buckets up to now.
func (l *failureLimiter) shared(now time.Time) {
	l.global.refillTo(now, l.burst*globalFailFactor, l.refill/globalFailFactor)
	l.overflow.refillTo(now, l.burst, l.refill)
}

// allow reports whether a call of remote may be verified.
func (l *failureLimiter) allow(remote string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.shared(now)
	b := l.level(remote, now)
	switch {
	case b != nil && b.tokens < 1:
		return false
	case l.isTrusted(remote, now):
		return true
	case l.global.tokens < 1:
		return false
	case b == nil && len(l.buckets) >= maxTrackedRemotes:
		return l.overflow.tokens >= 1
	}
	return true
}

// isTrusted reports a remote that authenticated within the trust window.
func (l *failureLimiter) isTrusted(remote string, now time.Time) bool {
	at, ok := l.trusted[remote]
	return ok && now.Sub(at) < trustWindow
}

// failed records an authentication failure of remote.
func (l *failureLimiter) failed(remote string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.shared(now)
	l.global.tokens = max(0, l.global.tokens-1)
	delete(l.trusted, remote)
	b := l.level(remote, now)
	if b == nil {
		if len(l.buckets) >= maxTrackedRemotes {
			l.prune(now)
		}
		if len(l.buckets) >= maxTrackedRemotes {
			l.overflow.tokens = max(0, l.overflow.tokens-1)
			return
		}
		b = &failBucket{tokens: float64(l.burst), at: now}
		l.buckets[remote] = b
	}
	b.tokens = max(0, b.tokens-1)
}

// succeeded records an authentication of remote: it stays verified when
// the global allowance is spent.
func (l *failureLimiter) succeeded(remote string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if at, ok := l.trusted[remote]; ok && now.Sub(at) < trustWindow/2 {
		return
	}
	if _, ok := l.trusted[remote]; !ok && len(l.trusted) >= maxTrackedRemotes {
		l.prune(now)
		if len(l.trusted) >= maxTrackedRemotes {
			return
		}
	}
	l.trusted[remote] = now
}

// prune forgets the remotes whose bucket is full again (never the others:
// the limiter fails closed rather than grow), the expired trusts and the
// stale warning states.
func (l *failureLimiter) prune(now time.Time) {
	for k := range l.buckets {
		if b := l.level(k, now); b.tokens >= float64(l.burst) {
			delete(l.buckets, k)
		}
	}
	for k, at := range l.trusted {
		if now.Sub(at) >= trustWindow {
			delete(l.trusted, k)
		}
	}
	for k, s := range l.logs {
		if now.Sub(s.last) > failLogWindow {
			delete(l.logs, k)
		}
	}
	if len(l.logs) >= maxTrackedRemotes {
		clear(l.logs)
	}
}

// shouldLog reports whether a refusal of key is to be logged now, with
// the number of refusals not logged since the previous warning.
func (l *failureLimiter) shouldLog(key string, now time.Time) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.logs[key]
	if s == nil {
		if len(l.logs) >= maxTrackedRemotes {
			l.prune(now)
		}
		l.logs[key] = &logState{last: now}
		return 0, true
	}
	if now.Sub(s.last) < failLogWindow {
		s.suppressed++
		return 0, false
	}
	n := s.suppressed
	s.last, s.suppressed = now, 0
	return n, true
}

// remoteHost returns the host of a remote address ("ip:port").
func remoteHost(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// remoteKey returns the remote of the failure limiter for a remote
// address ("ip:port"): the IPv4 address, or the /64 network of an IPv6
// address (whoever holds one address of a /64 usually holds them all).
func remoteKey(addr string) string {
	host := remoteHost(addr)
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.WithZone("").Unmap()
	if ip.Is4() {
		return ip.String()
	}
	p, _ := ip.Prefix(64)
	return p.String()
}
