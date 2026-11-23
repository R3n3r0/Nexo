package playback_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/r3n3r0/nexo/internal/clock"
	"github.com/r3n3r0/nexo/internal/domain"
	"github.com/r3n3r0/nexo/internal/service/lock"
	"github.com/r3n3r0/nexo/internal/service/playback"
	"github.com/r3n3r0/nexo/internal/service/storage"
	"github.com/r3n3r0/nexo/internal/service/sysstore"
	"github.com/r3n3r0/nexo/internal/testutil"
)

// protections protects the videos under courses/ of every bucket.
type protections struct{ p domain.MediaProtection }

func (f protections) GetMediaProtection(context.Context, string) (domain.MediaProtection, error) {
	return f.p, nil
}

func newProtection(t testing.TB, mut func(*domain.MediaProtection)) *domain.MediaProtection {
	t.Helper()
	p := &domain.MediaProtection{Enabled: true, Prefix: "courses/", TokenTTLSeconds: 3600}
	if mut != nil {
		mut(p)
	}
	require.NoError(t, p.Validate())
	return p
}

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

var testKey = []byte("0123456789abcdef0123456789abcdef")

func newService(t testing.TB, p *domain.MediaProtection, docs sysstore.Store, clk clock.Clock) playback.Service {
	t.Helper()
	svc, err := playback.New(playback.Deps{Protections: protections{*p}, Store: docs, Clock: clk}, playback.WithKey(testKey))
	require.NoError(t, err)
	return svc
}

func TestNewRequiresKey(t *testing.T) {
	_, err := playback.New(playback.Deps{Protections: protections{}})
	require.ErrorIs(t, err, domain.ErrInvalidArgument)
	_, err = playback.New(playback.Deps{}, playback.WithKey(testKey))
	require.ErrorIs(t, err, domain.ErrInvalidArgument)
}

// TestIssueVerify: a token plays its video until it expires; a token of
// another video, another version, another deployment or a tampered one
// does not, nor does a token following the current version play an older
// one; the claims are readable by the player.
//
// covers: S-OBJ-17
func TestIssueVerify(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC))
	svc := newService(t, newProtection(t, nil), nil, clk)

	tok, err := svc.Issue(ctx, playback.IssueRequest{Bucket: "lms", Key: "courses/intro.mp4", Subject: "student-1842", Watermark: "mario@example.com"})
	require.NoError(t, err)
	assert.Equal(t, clk.Now().Add(time.Hour).Unix(), tok.Claims.ExpiresAt, "the default TTL bounded by the protection")
	assert.Len(t, tok.Claims.SessionID, 32)

	payload, _, ok := strings.Cut(tok.Token, ".")
	require.True(t, ok)
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	require.NoError(t, err)
	var claims map[string]any
	require.NoError(t, json.Unmarshal(raw, &claims))
	assert.Equal(t, "mario@example.com", claims["wm"])

	c, err := svc.Verify(ctx, tok.Token, "lms", "courses/intro.mp4", "")
	require.NoError(t, err)
	assert.Equal(t, "student-1842", c.Subject)

	for name, tc := range map[string]struct{ token, bucket, key string }{
		"other key":    {tok.Token, "lms", "courses/other.mp4"},
		"other bucket": {tok.Token, "other", "courses/intro.mp4"},
		"tampered":     {strings.Replace(tok.Token, ".", "x.", 1), "lms", "courses/intro.mp4"},
		"garbage":      {"abc", "lms", "courses/intro.mp4"},
	} {
		_, err := svc.Verify(ctx, tc.token, tc.bucket, tc.key, "")
		require.ErrorIs(t, err, domain.ErrAccessDenied, name)
	}
	other, err := playback.New(playback.Deps{Protections: protections{}, Clock: clk}, playback.WithKey([]byte("another deployment key 32 bytes!")))
	require.NoError(t, err)
	_, err = other.Verify(ctx, tok.Token, "lms", "courses/intro.mp4", "")
	require.ErrorIs(t, err, domain.ErrAccessDenied, "another deployment")

	pinned, err := svc.Issue(ctx, playback.IssueRequest{Bucket: "lms", Key: "courses/intro.mp4", VersionID: "v1", Subject: "s"})
	require.NoError(t, err)
	_, err = svc.Verify(ctx, pinned.Token, "lms", "courses/intro.mp4", "v2")
	require.ErrorIs(t, err, domain.ErrAccessDenied, "another version")
	_, err = svc.Verify(ctx, pinned.Token, "lms", "courses/intro.mp4", "v1")
	require.NoError(t, err)
	_, err = svc.Verify(ctx, tok.Token, "lms", "courses/intro.mp4", "v1")
	require.ErrorIs(t, err, domain.ErrAccessDenied, "a token of the current version, asked for an older one")

	clk.Advance(time.Hour)
	_, err = svc.Verify(ctx, tok.Token, "lms", "courses/intro.mp4", "")
	require.ErrorIs(t, err, domain.ErrAccessDenied, "expired")
}

// TestIssueValidation: the subject is required, the TTL bounded by the
// protection of the video (24 h for an unprotected one).
//
// covers: S-OBJ-17
func TestIssueValidation(t *testing.T) {
	ctx := context.Background()
	svc := newService(t, newProtection(t, nil), nil, clock.NewFake(time.Now()))
	for name, req := range map[string]playback.IssueRequest{
		"no subject":    {Bucket: "lms", Key: "courses/a.mp4"},
		"control chars": {Bucket: "lms", Key: "courses/a.mp4", Subject: "a\nb"},
		"long TTL":      {Bucket: "lms", Key: "courses/a.mp4", Subject: "s", TTL: 2 * time.Hour},
		"short TTL":     {Bucket: "lms", Key: "courses/a.mp4", Subject: "s", TTL: time.Second},
		"long mark":     {Bucket: "lms", Key: "courses/a.mp4", Subject: "s", Watermark: strings.Repeat("x", 201)},
	} {
		_, err := svc.Issue(ctx, req)
		require.ErrorIs(t, err, domain.ErrInvalidArgument, name)
	}
	_, err := svc.Issue(ctx, playback.IssueRequest{Bucket: "lms", Subject: "s"})
	require.ErrorIs(t, err, domain.ErrInvalidObjectName, "no key")
	_, err = svc.Issue(ctx, playback.IssueRequest{Bucket: "lms", Key: "public/a.mp4", Subject: "s", TTL: 20 * time.Hour})
	require.NoError(t, err, "an unprotected video takes up to 24 h")
}

// TestRevocation: a revoked token, or every token of a revoked viewer,
// stops playing on every node (after the refresh of the other node); a
// token issued after the revocation of its viewer plays, even within the
// same second (a revocation of a viewer stored before, in seconds,
// revokes that whole second); revoking a session in a bucket leaves the
// token of another bucket alone, a revocation stored before (by session
// id alone) still applies.
//
// covers: S-OBJ-17
func TestRevocation(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC))
	docs := newDocs(t)
	p := newProtection(t, nil)
	node1, node2 := newService(t, p, docs, clk), newService(t, p, docs, clk)
	issue := func(subject string) *playback.Token {
		tok, err := node1.Issue(ctx, playback.IssueRequest{Bucket: "lms", Key: "courses/a.mp4", Subject: subject})
		require.NoError(t, err)
		return tok
	}
	verify := func(svc playback.Service, tok *playback.Token) error {
		_, err := svc.Verify(ctx, tok.Token, "lms", "courses/a.mp4", "")
		return err
	}
	a, b := issue("alice"), issue("bob")
	require.NoError(t, verify(node2, a), "node2 caches the revocations")

	require.NoError(t, node1.Revoke(ctx, "other", a.Claims.SessionID))
	require.NoError(t, verify(node1, a), "revoked in another bucket")
	require.NoError(t, node1.Revoke(ctx, "lms", a.Claims.SessionID))
	require.ErrorIs(t, verify(node1, a), domain.ErrAccessDenied)
	clk.Advance(playback.DefaultRefresh)
	require.ErrorIs(t, verify(node2, a), domain.ErrAccessDenied, "node2 after its refresh")
	require.NoError(t, verify(node2, b))

	clk.Advance(time.Second)
	require.NoError(t, node2.RevokeSubject(ctx, "lms", "bob"))
	require.ErrorIs(t, verify(node2, b), domain.ErrAccessDenied)
	clk.Advance(time.Second)
	require.NoError(t, verify(node2, issue("bob")), "a token issued afterwards")

	clk.Advance(time.Millisecond)
	before := issue("dave")
	clk.Advance(time.Millisecond)
	require.NoError(t, node1.RevokeSubject(ctx, "lms", "dave"))
	clk.Advance(time.Millisecond)
	after := issue("dave")
	require.ErrorIs(t, verify(node1, before), domain.ErrAccessDenied)
	require.NoError(t, verify(node1, after), "a token issued right after, in the same second")
	clk.Advance(playback.DefaultRefresh)
	require.NoError(t, verify(node2, after), "on the other node")

	// A revocation stored before, in seconds: the tokens of that second
	// are revoked, the later ones play.
	sum := sha256.Sum256([]byte("lms\x00erin"))
	seconds, err := json.Marshal(map[string]int64{"before": clk.Now().Unix(), "exp": clk.Now().Add(time.Hour).Unix()})
	require.NoError(t, err)
	require.NoError(t, docs.Put(ctx, "media/playback/subjects/"+hex.EncodeToString(sum[:16]), seconds))
	same := issue("erin")
	clk.Advance(playback.DefaultRefresh)
	require.ErrorIs(t, verify(node2, same), domain.ErrAccessDenied, "issued in the second of a revocation stored before")
	require.NoError(t, verify(node2, issue("erin")), "issued after a revocation stored before")

	require.ErrorIs(t, node1.Revoke(ctx, "lms", "../x"), domain.ErrInvalidArgument)
	require.ErrorIs(t, node1.Revoke(ctx, "", a.Claims.SessionID), domain.ErrInvalidArgument)

	legacy := issue("carol")
	stored, err := json.Marshal(map[string]int64{"exp": clk.Now().Add(time.Hour).Unix()})
	require.NoError(t, err)
	require.NoError(t, docs.Put(ctx, "media/playback/revoked/"+legacy.Claims.SessionID, stored))
	clk.Advance(playback.DefaultRefresh)
	require.ErrorIs(t, verify(node2, legacy), domain.ErrAccessDenied, "a revocation stored before")
}

// TestSessions: a new stream of a viewer beyond MaxSessions replaces the
// oldest one, on every node; the streams of other viewers and buckets are
// not counted; -1 lifts the limit.
//
// covers: S-OBJ-17
func TestSessions(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC))
	docs := newDocs(t)
	p := newProtection(t, func(p *domain.MediaProtection) { p.MaxSessions = 1 })
	node1, node2 := newService(t, p, docs, clk), newService(t, p, docs, clk)
	claims := func(bucket, subject string) *playback.Claims {
		tok, err := node1.Issue(ctx, playback.IssueRequest{Bucket: bucket, Key: "courses/a.mp4", Subject: subject})
		require.NoError(t, err)
		return &tok.Claims
	}
	key := func(svc playback.Service, c *playback.Claims) error {
		return svc.AuthorizeKey(ctx, c, p, 0, time.Minute)
	}
	first := claims("lms", "alice")
	require.NoError(t, key(node1, first))
	require.NoError(t, key(node1, first), "again")
	require.NoError(t, key(node1, claims("lms", "bob")), "another viewer")
	require.NoError(t, key(node1, claims("other", "alice")), "another bucket")

	second := claims("lms", "alice")
	require.NoError(t, key(node2, second), "the newest stream wins")
	require.ErrorIs(t, key(node2, first), domain.ErrAccessDenied)
	clk.Advance(playback.DefaultRefresh)
	require.ErrorIs(t, key(node1, first), domain.ErrAccessDenied, "on the other node")
	require.NoError(t, key(node1, second))

	unlimited := newProtection(t, func(p *domain.MediaProtection) { p.MaxSessions = -1 })
	for range 3 {
		require.NoError(t, node1.AuthorizeKey(ctx, claims("lms", "carol"), unlimited, 0, time.Minute))
	}
}

// barrierStore holds the first reads of the streams of the viewers until
// n of them are pending: the streams starting together read the same
// document.
type barrierStore struct {
	sysstore.Store
	mu      sync.Mutex
	pending int
	release chan struct{}
}

func (b *barrierStore) Get(ctx context.Context, path string) ([]byte, error) {
	if strings.HasPrefix(path, "media/playback/viewers/") {
		b.mu.Lock()
		b.pending--
		if b.pending == 0 {
			close(b.release)
		}
		wait := b.pending >= 0
		b.mu.Unlock()
		if wait {
			select {
			case <-b.release:
			case <-time.After(5 * time.Second):
			}
		}
	}
	return b.Store.Get(ctx, path)
}

// TestSessionsConcurrent: streams of a viewer starting together on several
// nodes are all counted: beyond MaxSessions the oldest is replaced, none
// is lost.
//
// covers: S-OBJ-17
func TestSessionsConcurrent(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC))
	const streams = 3
	docs := &barrierStore{Store: newDocs(t), pending: streams, release: make(chan struct{})}
	p := newProtection(t, func(p *domain.MediaProtection) { p.MaxSessions = streams - 1 })
	locks := lock.NewLocal(lock.Deps{})
	var wg sync.WaitGroup
	for range streams {
		svc, err := playback.New(playback.Deps{Protections: protections{*p}, Store: docs, Locks: locks, Clock: clk}, playback.WithKey(testKey))
		require.NoError(t, err)
		tok, err := svc.Issue(ctx, playback.IssueRequest{Bucket: "lms", Key: "courses/a.mp4", Subject: "alice"})
		require.NoError(t, err)
		wg.Go(func() { assert.NoError(t, svc.AuthorizeKey(ctx, &tok.Claims, p, 0, time.Minute)) })
	}
	wg.Wait()

	stored, err := docs.List(ctx, "media/playback/viewers")
	require.NoError(t, err)
	require.Len(t, stored, 1)
	for _, raw := range stored {
		var doc struct {
			Sessions []json.RawMessage `json:"sessions"`
			Evicted  []json.RawMessage `json:"evicted"`
		}
		require.NoError(t, json.Unmarshal(raw, &doc))
		assert.Len(t, doc.Sessions, streams-1, "the live streams: %s", raw)
		assert.Len(t, doc.Evicted, 1, "the stream replaced: %s", raw)
	}
}

// TestPace: a stream gets the burst of periods at once, then about
// PaceFactor periods per period of playback; the periods it already got
// are free (seeking back).
//
// covers: S-OBJ-17
func TestPace(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC))
	p := newProtection(t, func(p *domain.MediaProtection) { p.PaceFactor = 2 })
	svc := newService(t, p, nil, clk)
	tok, err := svc.Issue(ctx, playback.IssueRequest{Bucket: "lms", Key: "courses/a.mp4", Subject: "s"})
	require.NoError(t, err)
	c := &tok.Claims
	key := func(period int) error { return svc.AuthorizeKey(ctx, c, p, period, time.Minute) }

	for period := range playback.DefaultBurst {
		require.NoError(t, key(period))
	}
	require.ErrorIs(t, key(3), domain.ErrTooManyRequests, "a downloader stops after the burst")
	require.NoError(t, key(0), "a period already fetched")
	clk.Advance(30 * time.Second)
	require.NoError(t, key(3), "half a period played: one more at pace 2")
	require.ErrorIs(t, key(4), domain.ErrTooManyRequests)
	clk.Advance(30 * time.Second)
	require.NoError(t, key(10), "a seek forward")
	require.ErrorIs(t, key(11), domain.ErrTooManyRequests)
}
