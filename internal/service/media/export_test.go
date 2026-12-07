package media

import (
	"crypto/rand"
	"encoding/json"
	"fmt"

	"github.com/r3n3r0/nexo/internal/domain"
)

// SealBucketTrace seals the trace record of a token as the deployments
// before the system store kept it in the bucket: its key under
// domain.MediaTracePrefix and its content.
func SealBucketTrace(svc Service, t domain.MediaTrace) (string, []byte, error) {
	s := svc.(*service)
	code := s.traceCode(t.SessionID)
	t.Code = fmt.Sprintf("%016x", code)
	plain, err := json.Marshal(t)
	if err != nil {
		return "", nil, err
	}
	aead, err := s.traceAEAD()
	if err != nil {
		return "", nil, err
	}
	key := fmt.Sprintf("%s%04x/%016x.%s", domain.MediaTracePrefix, code&0xffff, code, t.SessionID)
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", nil, err
	}
	return key, aead.Seal(nonce, nonce, plain, []byte(key)), nil
}
