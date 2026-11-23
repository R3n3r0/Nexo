package object

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/r3n3r0/nexo/internal/domain"
	"github.com/r3n3r0/nexo/internal/service/event"
	"github.com/r3n3r0/nexo/internal/service/storage"
)

// DeleteObject implements Service. Deletes are idempotent: removing a
// missing object or version succeeds. Without a version id, a versioned
// bucket gets a delete marker (a fresh version when versioning is enabled,
// the null version when it is suspended); an unversioned bucket loses the
// object.
func (l *layer) DeleteObject(ctx context.Context, bucket, key string, opts DeleteObjectOptions) (DeletedObject, error) {
	if err := validObject(bucket, key); err != nil {
		return DeletedObject{}, err
	}
	// A delete marker may create the key: the placement locks are needed.
	ctx, unlock, err := l.lockWrite(ctx, bucket, key)
	if err != nil {
		return DeletedObject{}, err
	}
	defer unlock()
	st, err := l.storeFor(ctx, bucket, key, opts.VersionID)
	if err != nil {
		return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, err)
	}
	if err := l.statBucket(ctx, st, bucket); err != nil {
		return DeletedObject{}, err
	}
	if opts.VersionID != "" {
		return l.deleteVersion(ctx, st, bucket, key, opts.VersionID, opts.BypassGovernance, conditionsOf(opts))
	}
	cfg, err := l.bucketConfig(ctx, bucket)
	if err != nil {
		return DeletedObject{}, err
	}
	if conds := conditionsOf(opts); !conds.none() {
		cur, err := st.ReadVersion(ctx, bucket, key, "", false)
		if err != nil && !isNotFound(err) {
			return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, err)
		}
		if err := conds.check(err == nil, cur, bucket, key); err != nil {
			return DeletedObject{}, err
		}
	}
	modTime := opts.ModTime
	if modTime.IsZero() {
		modTime = l.commitTime(ctx, bucket, key)
	}
	switch cfg.Versioning {
	case domain.VersioningEnabled, domain.VersioningSuspended:
		marker := storage.FileInfo{ModTime: modTime, MarkDeleted: true, Versioned: true}
		reported := nullVersion
		if cfg.Versioning == domain.VersioningEnabled {
			marker.VersionID = l.newID()
			if opts.MarkerVersionID != "" && opts.MarkerVersionID != nullVersion {
				marker.VersionID = opts.MarkerVersionID
				// The id of a replicated marker may be taken: by the same
				// marker (a retry), or by a version it must not replace.
				cur, taken, err := l.takenVersion(ctx, bucket, key, marker.VersionID)
				if err != nil {
					return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, err)
				}
				if taken {
					if !sameReplica(bucket, key, cur, true, modTime, 0, "") {
						return DeletedObject{}, versionTaken(bucket, key, marker.VersionID)
					}
					return DeletedObject{Key: key, DeleteMarker: true, DeleteMarkerVersionID: marker.VersionID}, nil
				}
			}
			reported = marker.VersionID
		}
		if err := l.checkVersionCount(ctx, bucket, key, marker.VersionID); err != nil {
			return DeletedObject{}, err
		}
		if err := checkLocks(ctx); err != nil {
			return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, err)
		}
		if err := st.DeleteVersion(ctx, bucket, key, marker); err != nil {
			return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, lockErr(ctx, err))
		}
		l.publish(ctx, event.ObjectRemovedDeleteMarkerCreated, bucket, domain.ObjectInfo{Bucket: bucket, Key: key, VersionID: reported, IsDeleteMarker: true, ModTime: modTime})
		return DeletedObject{Key: key, DeleteMarker: true, DeleteMarkerVersionID: reported}, nil
	default:
		cur, err := st.ReadVersion(ctx, bucket, key, "", false)
		if err != nil {
			if isNotFound(err) {
				return DeletedObject{Key: key}, nil
			}
			return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, err)
		}
		if err := checkDeletable(objectInfo(bucket, key, cur), l.now(), opts.BypassGovernance); err != nil {
			return DeletedObject{}, err
		}
		if err := checkLocks(ctx); err != nil {
			return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, err)
		}
		if err := st.DeleteVersion(ctx, bucket, key, storage.FileInfo{VersionID: cur.VersionID}); err != nil && !errors.Is(err, domain.ErrNoSuchVersion) && !isNotFound(err) {
			return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, lockErr(ctx, err))
		}
		// The time of the removal orders its event after the version's.
		l.publishAt(ctx, event.ObjectRemovedDelete, bucket, objectInfo(bucket, key, cur), modTime)
		return DeletedObject{Key: key}, nil
	}
}

// deleteVersion permanently removes one version or delete marker
// ("null" is the null version); a missing version is not an error (S3
// deletes are idempotent). A version protected by Object Lock stays
// (checkDeletable).
func (l *layer) deleteVersion(ctx context.Context, st store, bucket, key, versionID string, bypassGovernance bool, conds deleteConditions) (DeletedObject, error) {
	stored := versionID
	if versionID == nullVersion {
		stored = ""
	}
	gone := DeletedObject{Key: key, VersionID: versionID}
	cur, err := st.ReadVersion(ctx, bucket, key, versionID, false)
	if err != nil {
		if !isNotFound(err) && !errors.Is(err, domain.ErrNoSuchVersion) {
			return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, err)
		}
		if conds.none() {
			return gone, nil
		}
	}
	if err := conds.check(err == nil, cur, bucket, key); err != nil {
		return DeletedObject{}, err
	}
	if err := checkDeletable(objectInfo(bucket, key, cur), l.now(), bypassGovernance); err != nil {
		return DeletedObject{}, err
	}
	if err := checkLocks(ctx); err != nil {
		return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, err)
	}
	at := l.commitTime(ctx, bucket, key)
	if err := st.DeleteVersion(ctx, bucket, key, storage.FileInfo{VersionID: stored}); err != nil {
		if isNotFound(err) || errors.Is(err, domain.ErrNoSuchVersion) {
			return gone, nil
		}
		return DeletedObject{}, fmt.Errorf("%s: delete %s/%s: %w", l.name, bucket, key, lockErr(ctx, err))
	}
	del := DeletedObject{Key: key, VersionID: versionID, DeleteMarker: cur.Deleted}
	if cur.Deleted {
		del.DeleteMarkerVersionID = versionID
	}
	info := objectInfo(bucket, key, cur)
	l.labelNull(ctx, bucket, &info)
	l.publishAt(ctx, event.ObjectRemovedDelete, bucket, info, at)
	return del, nil
}

// deleteConditions are the preconditions of a delete
// (DeleteObjectOptions.IfModTime and IfMatch).
type deleteConditions struct {
	ifModTime time.Time
	ifMatch   string
}

// conditionsOf returns the preconditions of opts.
func conditionsOf(opts DeleteObjectOptions) deleteConditions {
	return deleteConditions{ifModTime: opts.IfModTime, ifMatch: opts.IfMatch}
}

// none reports whether the delete is unconditional.
func (c deleteConditions) none() bool { return c.ifModTime.IsZero() && c.ifMatch == "" }

// check fails a conditional delete whose target version (cur, when
// exists) no longer has the modification time it was evaluated with, or
// does not match If-Match (a missing version or a delete marker matches
// nothing, not even "*").
func (c deleteConditions) check(exists bool, cur storage.FileInfo, bucket, key string) error {
	if !c.ifModTime.IsZero() && (!exists || !cur.ModTime.Equal(c.ifModTime)) {
		return fmt.Errorf("%w: %s/%s: the version to delete changed", domain.ErrPreconditionFailed, bucket, key)
	}
	if c.ifMatch != "" && (!exists || cur.Deleted || !etagMatches(c.ifMatch, objectInfo(bucket, key, cur).ETag)) {
		return fmt.Errorf("%w: %s/%s: If-Match", domain.ErrPreconditionFailed, bucket, key)
	}
	return nil
}

// DeleteObjects implements Service.
func (l *layer) DeleteObjects(ctx context.Context, in DeleteObjectsInput) (DeleteObjectsResult, error) {
	if err := validBucket(in.Bucket); err != nil {
		return DeleteObjectsResult{}, err
	}
	if len(in.Objects) == 0 {
		return DeleteObjectsResult{}, domain.NewS3Error(domain.ErrMalformedXML, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema: no objects to delete")
	}
	if len(in.Objects) > maxListKeys {
		return DeleteObjectsResult{}, domain.NewS3Error(domain.ErrMalformedXML, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema: too many keys (max 1000)")
	}
	if _, err := l.sets[0].StatVol(ctx, in.Bucket); err != nil {
		return DeleteObjectsResult{}, fmt.Errorf("%s: delete objects in %s: %w", l.name, in.Bucket, err)
	}
	// The keys are deleted concurrently, each under its own lock, and
	// reported in the order of the request.
	type outcome struct {
		done bool
		del  DeletedObject
		err  error
	}
	outcomes := make([]outcome, len(in.Objects))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(deleteObjectsWorkers, len(in.Objects)) {
		wg.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= len(in.Objects) || ctx.Err() != nil {
					return
				}
				o := in.Objects[i]
				outcomes[i].del, outcomes[i].err = l.DeleteObject(ctx, in.Bucket, o.Key,
					DeleteObjectOptions{VersionID: o.VersionID, BypassGovernance: in.BypassGovernance})
				outcomes[i].done = true
			}
		})
	}
	wg.Wait()
	res := DeleteObjectsResult{}
	for i, o := range in.Objects {
		if !outcomes[i].done {
			// Not attempted: the request ended.
			return res, context.Cause(ctx)
		}
		if err := outcomes[i].err; err != nil {
			res.Errors = append(res.Errors, DeleteError{Key: o.Key, VersionID: o.VersionID, Err: err})
			continue
		}
		if !in.Quiet {
			res.Deleted = append(res.Deleted, outcomes[i].del)
		}
	}
	return res, nil
}
