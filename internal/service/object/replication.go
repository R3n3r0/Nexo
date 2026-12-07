package object

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/r3n3r0/nexo/internal/domain"
	"github.com/r3n3r0/nexo/internal/service/crypto"
	"github.com/r3n3r0/nexo/internal/service/storage"
)

// replicaKey marks the context of a request of the replication of another
// site.
type replicaKey struct{}

// WithReplica marks ctx as the context of a write or a deletion made by
// the replication of another site (S-BKT-12): the replication of this
// site does not send it back (no loop between sites replicating to each
// other).
func WithReplica(ctx context.Context) context.Context {
	return context.WithValue(ctx, replicaKey{}, true)
}

// IsReplica reports a context marked by WithReplica.
func IsReplica(ctx context.Context) bool {
	v, _ := ctx.Value(replicaKey{}).(bool)
	return v
}

// setReplicationMeta records the replication state of a new version in
// meta: REPLICA for a version written by the replication of another site;
// PENDING, with every destination of the rules that select it, for a
// version the replication configuration of the bucket selects (by key and
// tags). An SSE-C version is never replicated: its key is the client's.
func setReplicationMeta(meta map[string]string, cfg BucketConfig, key string, replica bool) {
	for k := range meta {
		if k == metaReplicationStatus || strings.HasPrefix(k, metaReplicationTargetPrefix) {
			delete(meta, k)
		}
	}
	if replica {
		meta[metaReplicationStatus] = string(domain.ReplicationReplica)
		return
	}
	if cfg.Replication == nil || crypto.InfoOf(meta).Type == domain.SSEC {
		return
	}
	rules := cfg.Replication.Destinations(key, decodeTags(meta[metaTagging]))
	if len(rules) == 0 {
		return
	}
	meta[metaReplicationStatus] = string(domain.ReplicationPending)
	for _, r := range rules {
		meta[metaReplicationTargetPrefix+r.Destination.Bucket] = string(domain.ReplicationPending)
	}
}

// keepReplicaETag stores the ETag a replica has at its source in place of
// the one computed here, when the version is stored unencrypted (the ETag
// of an encrypted version is the one its encryption gives).
func keepReplicaETag(meta map[string]string, etag string) {
	if etag != "" && crypto.InfoOf(meta).Type == domain.SSENone {
		meta[metaETag] = etag
	}
}

// SetReplicationStatus implements Service.
func (l *layer) SetReplicationStatus(ctx context.Context, bucket, key, versionID, target string, status domain.ReplicationStatus) (domain.ObjectInfo, error) {
	if target == "" || !domain.ValidReplicationStatus(status) {
		return domain.ObjectInfo{}, fmt.Errorf("%w: replication state %q of target %q", domain.ErrInvalidArgument, status, target)
	}
	return l.updateMeta(ctx, bucket, key, versionID, func(_ storage.FileInfo, meta map[string]string) error {
		meta[metaReplicationTargetPrefix+target] = string(status)
		states := map[string]domain.ReplicationStatus{}
		for k, v := range meta {
			if t, ok := strings.CutPrefix(k, metaReplicationTargetPrefix); ok {
				states[t] = domain.ReplicationStatus(v)
			}
		}
		meta[metaReplicationStatus] = string(domain.OverallReplicationStatus(states))
		return nil
	}, "")
}

// takenVersion returns the version versionID of bucket/key when it exists
// already: a write of the replication of another site names the id of
// the version it writes ("" and the null version are never taken). It
// runs under the write lock of the key.
func (l *layer) takenVersion(ctx context.Context, bucket, key, versionID string) (storage.FileInfo, bool, error) {
	if versionID == "" || versionID == nullVersion {
		return storage.FileInfo{}, false, nil
	}
	st, err := l.storeFor(ctx, bucket, key, versionID)
	if err != nil {
		return storage.FileInfo{}, false, err
	}
	cur, err := st.ReadVersion(ctx, bucket, key, versionID, false)
	switch {
	case err == nil:
		return cur, true, nil
	case isNotFound(err) || errors.Is(err, domain.ErrNoSuchVersion):
		return storage.FileInfo{}, false, nil
	default:
		return storage.FileInfo{}, false, err
	}
}

// sameReplica reports whether cur, the version already holding the id a
// write of the replication names, is the version that write carries: a
// retry whose first attempt was committed (its response lost). It is of
// the same kind (delete marker or not), has the same time and, for a
// version, the same size and, when stored unencrypted, the same ETag
// (that of an encrypted version is opaque). Such a write is a no-op; any
// other is refused (versionTaken): a version id never passes to another
// version, so a replica request can neither replace a version (dropping
// its Object Lock protection) nor turn it into a delete marker.
func sameReplica(bucket, key string, cur storage.FileInfo, marker bool, modTime time.Time, size int64, etag string) bool {
	if cur.Deleted != marker || !cur.ModTime.Equal(modTime) {
		return false
	}
	if marker {
		return true
	}
	if objectInfo(bucket, key, cur).Size != size {
		return false
	}
	return crypto.InfoOf(cur.Metadata).Type != domain.SSENone || etag == "" || strings.EqualFold(cur.Metadata[metaETag], etag)
}

// versionTaken refuses a write of the replication naming the id of a
// different version.
func versionTaken(bucket, key, versionID string) error {
	return domain.NewS3Error(domain.ErrConflict, "OperationAborted",
		fmt.Sprintf("Version %s of %s/%s already exists and is not the replicated one.", versionID, bucket, key))
}
