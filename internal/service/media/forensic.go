package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/r3n3r0/nexo/internal/domain"
)

// The forensic watermark (docs/proposals/video-protection.md §11): the
// media worker derives two variants of every rendition of a marked video,
// A and B, differing by an invisible pattern; the segment n of a stream
// comes from the variant bit n mod 64 of the code of its playback token
// selects (traceBit). The code derives from the session id of the token
// and the protection key: no one else computes it. At the issue of a
// token, its trace record (whom the code names) is stored in the system
// store, encrypted, out of reach of the clients of the bucket: Trace finds
// it back from the bits read from a leaked copy. The deployments before
// kept the records in the bucket (domain.MediaTracePrefix): Trace reads
// them too.

// Labels of the keys of the forensic watermark.
const (
	traceCodeLabel   = "nexo/media/forensic-code-v1\x00"
	traceRecordLabel = "nexo/media/forensic-record-v1\x00"
)

// maxTraceScan bounds the trace records a search reads.
const maxTraceScan = 1_000_000

// docsTraces is the directory of the trace records in the system store:
// docsTraces/<bucket>/<low 8 bits of the code>/<code>.<session id>.
const docsTraces = "media/forensic"

// traceCode is the code of the streams of a playback token.
func (s *service) traceCode(sessionID string) uint64 {
	mac := hmac.New(sha256.New, s.opts.protectionKey)
	mac.Write([]byte(traceCodeLabel + sessionID))
	return binary.BigEndian.Uint64(mac.Sum(nil)[:8])
}

// traceBit is the bit of a code segment n carries: 1 serves the B variant.
func traceBit(code uint64, n int) uint64 {
	return code >> (uint(n) % domain.MediaTraceBits) & 1 // #nosec G115 -- n is a non-negative segment number
}

// forensicViewer reports whether a request plays the forensic watermark:
// a playback token of a video its protection marks.
func forensicViewer(src Source, prot *domain.MediaProtection) bool {
	return src.Viewer != "" && prot != nil && prot.Forensic
}

// errForensicNotReady refuses the stream of a marked video before the
// media worker derived its variants: it never streams unmarked.
func errForensicNotReady(src Source) error {
	return fmt.Errorf("%w: the forensic watermark of %s/%s is not ready (the media worker derives its renditions)", domain.ErrServiceUnavailable, src.Bucket, src.Key)
}

// variantB returns the presentation of the B variant of a resolved
// rendition when it lines up with the A variant a (the same segments, the
// same init segment): nil when the rendition has none or it does not.
func (s *service) variantB(ctx context.Context, src Source, a *cached) *cached {
	if src.variantB == "" {
		return nil
	}
	b, err := s.load(ctx, Source{Bucket: src.Bucket, Key: src.variantB})
	if err != nil {
		s.deps.Logger.WarnContext(ctx, "media: forensic variant unreadable", "bucket", src.Bucket, "key", src.variantB, "err", err)
		return nil
	}
	if !slices.EqualFunc(a.p.segments, b.p.segments, func(x, y segment) bool { return x.start == y.start && x.end == y.end }) {
		s.deps.Logger.WarnContext(ctx, "media: forensic variants do not line up", "bucket", src.Bucket, "key", src.Key)
		return nil
	}
	a.initOnce.Do(func() { a.init, a.initErr = a.p.initSegment() })
	b.initOnce.Do(func() { b.init, b.initErr = b.p.initSegment() })
	if a.initErr != nil || b.initErr != nil || !bytes.Equal(a.init, b.init) {
		s.deps.Logger.WarnContext(ctx, "media: forensic variants differ in their init segment", "bucket", src.Bucket, "key", src.Key)
		return nil
	}
	return b
}

// traceDir is the directory of the system store holding the trace
// records of a bucket whose code ends with the 8 bits of code.
func traceDir(bucket string, code uint64) string {
	return fmt.Sprintf("%s/%s/%02x", docsTraces, bucket, code&0xff)
}

// traceAEAD is the cipher of the trace records.
func (s *service) traceAEAD() (cipher.AEAD, error) {
	mac := hmac.New(sha256.New, s.opts.protectionKey)
	mac.Write([]byte(traceRecordLabel))
	block, err := aes.NewCipher(mac.Sum(nil)[:16])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// RecordTrace implements Service.
func (s *service) RecordTrace(ctx context.Context, t domain.MediaTrace) error {
	if len(s.opts.protectionKey) == 0 {
		return fmt.Errorf("%w: no protection key", domain.ErrInvalidArgument)
	}
	if s.deps.Store == nil {
		return fmt.Errorf("%w: the trace records need the system store", domain.ErrServiceUnavailable)
	}
	if t.SessionID == "" || strings.Trim(t.SessionID, "0123456789abcdef") != "" {
		return fmt.Errorf("%w: invalid session id %q", domain.ErrInvalidArgument, t.SessionID)
	}
	code := s.traceCode(t.SessionID)
	t.Code = fmt.Sprintf("%016x", code)
	plain, err := json.Marshal(t)
	if err != nil {
		return err
	}
	aead, err := s.traceAEAD()
	if err != nil {
		return err
	}
	path := fmt.Sprintf("%s/%016x.%s", traceDir(t.Bucket, code), code, t.SessionID)
	nonce := make([]byte, aead.NonceSize(), aead.NonceSize()+len(plain)+aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	// Bound to its path: a record cannot be passed off as another.
	if err := s.deps.Store.Put(ctx, path, aead.Seal(nonce, nonce, plain, []byte(path))); err != nil {
		return fmt.Errorf("media: trace record: %w", err)
	}
	return nil
}

// Trace implements Service.
func (s *service) Trace(ctx context.Context, bucket, read string, limit int) ([]domain.MediaTraceMatch, error) {
	want, mask, err := domain.ParseMediaTraceBits(read)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	aead, err := s.traceAEAD()
	if err != nil {
		return nil, err
	}
	// The low bits of the code name the directory of a record (8 in the
	// system store, 16 in the bucket): known, that directory is read
	// first. The match tolerates wrong bits, which may be among them too:
	// unless a record there agrees with every bit, every other record is
	// read as well.
	sc := &traceScan{aead: aead, bucket: bucket, want: want, mask: mask}
	storeDir, bucketDir := "", ""
	if mask&0xff == 0xff {
		storeDir = traceDir(bucket, want)
		if err := s.scanStoredTraces(ctx, sc, storeDir); err != nil {
			return nil, err
		}
	}
	if mask&0xffff == 0xffff {
		bucketDir = fmt.Sprintf("%s%04x/", domain.MediaTracePrefix, want&0xffff)
		if err := s.scanTraces(ctx, sc, bucketDir, ""); err != nil {
			return nil, err
		}
	}
	if !slices.ContainsFunc(sc.matches, func(m domain.MediaTraceMatch) bool { return m.Agree == m.Compared }) {
		for low := range uint64(256) {
			if dir := traceDir(bucket, low); dir != storeDir {
				if err := s.scanStoredTraces(ctx, sc, dir); err != nil {
					return nil, err
				}
			}
		}
		if err := s.scanTraces(ctx, sc, domain.MediaTracePrefix, bucketDir); err != nil {
			return nil, err
		}
	}
	matches := sc.matches
	slices.SortFunc(matches, func(a, b domain.MediaTraceMatch) int {
		if d := (b.Agree - b.Compared) - (a.Agree - a.Compared); d != 0 {
			return d
		}
		return int(b.IssuedAt - a.IssuedAt)
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches, nil
}

// traceScan is a search of the trace records of a bucket agreeing with
// the bits want of mask.
type traceScan struct {
	aead    cipher.AEAD
	bucket  string
	want    uint64
	mask    uint64
	scanned int
	matches []domain.MediaTraceMatch
}

// agrees returns the bits of the code a record name holds
// (<code>.<session id>) agreeing with the search, ok when they are enough
// for the record to name the token.
func (sc *traceScan) agrees(name string) (agree, compared int, ok bool) {
	codeHex, _, found := strings.Cut(name, ".")
	if !found {
		return 0, 0, false
	}
	code, err := strconv.ParseUint(codeHex, 16, 64)
	if err != nil {
		return 0, 0, false
	}
	compared = bits.OnesCount64(sc.mask)
	agree = compared - bits.OnesCount64((code^sc.want)&sc.mask)
	// More than an eighth of the bits wrong: not this token.
	return agree, compared, (compared-agree)*8 <= compared
}

// scanStoredTraces adds the trace records of a directory of the system
// store agreeing with the search.
func (s *service) scanStoredTraces(ctx context.Context, sc *traceScan, dir string) error {
	if s.deps.Store == nil || sc.scanned >= maxTraceScan {
		return nil
	}
	docs, err := s.deps.Store.List(ctx, dir)
	if err != nil {
		return fmt.Errorf("media: trace records: %w", err)
	}
	for name, data := range docs {
		sc.scanned++
		agree, compared, ok := sc.agrees(name)
		if !ok {
			continue
		}
		t, err := openTrace(sc.aead, data, dir+"/"+name)
		if err != nil {
			s.deps.Logger.WarnContext(ctx, "media: trace record unreadable", "bucket", sc.bucket, "record", name, "err", err)
			continue
		}
		sc.matches = append(sc.matches, domain.MediaTraceMatch{MediaTrace: *t, Agree: agree, Compared: compared})
	}
	return nil
}

// scanTraces adds the trace records the deployments before kept in the
// bucket under prefix (but those under skip, already read) agreeing with
// the search.
func (s *service) scanTraces(ctx context.Context, sc *traceScan, prefix, skip string) error {
	in := domain.ListObjectsInput{Bucket: sc.bucket, Prefix: prefix}
	for sc.scanned < maxTraceScan {
		page, err := s.deps.Objects.ListObjects(ctx, in)
		if err != nil {
			return err
		}
		for _, o := range page.Objects {
			if skip != "" && strings.HasPrefix(o.Key, skip) {
				continue
			}
			sc.scanned++
			_, file, found := strings.Cut(strings.TrimPrefix(o.Key, domain.MediaTracePrefix), "/")
			if !found {
				continue
			}
			agree, compared, ok := sc.agrees(file)
			if !ok {
				continue
			}
			t, err := s.readTrace(ctx, sc.aead, sc.bucket, o.Key)
			if err != nil {
				s.deps.Logger.WarnContext(ctx, "media: trace record unreadable", "bucket", sc.bucket, "key", o.Key, "err", err)
				continue
			}
			sc.matches = append(sc.matches, domain.MediaTraceMatch{MediaTrace: *t, Agree: agree, Compared: compared})
		}
		if !page.IsTruncated {
			break
		}
		in.ContinuationToken = page.NextContinuationToken
	}
	return nil
}

// readTrace reads and opens a trace record of the bucket.
func (s *service) readTrace(ctx context.Context, aead cipher.AEAD, bucket, key string) (*domain.MediaTrace, error) {
	data, err := s.readSmall(ctx, bucket, key)
	if err != nil {
		return nil, err
	}
	return openTrace(aead, data, key)
}

// openTrace opens a sealed trace record, bound to where it is stored.
func openTrace(aead cipher.AEAD, data []byte, where string) (*domain.MediaTrace, error) {
	if len(data) < aead.NonceSize()+aead.Overhead() {
		return nil, errors.New("record too short")
	}
	plain, err := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], []byte(where))
	if err != nil {
		return nil, errors.New("record not sealed by this deployment")
	}
	var t domain.MediaTrace
	if err := json.Unmarshal(plain, &t); err != nil {
		return nil, err
	}
	return &t, nil
}
