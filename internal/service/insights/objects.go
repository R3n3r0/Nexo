package insights

import (
	"context"

	"github.com/r3n3r0/nexo/internal/domain"
	"github.com/r3n3r0/nexo/internal/service/object"
)

// objects records the reads and writes of the APIs that go through it.
type objects struct {
	object.Service
	rec Recorder
}

var _ object.Service = (*objects)(nil)

// WrapObjects decorates the object layer the APIs read and write through
// with the recorder: a served GetObject is a read of its length, the
// source of a CopyObject a read of its size, PutObject, CopyObject and
// CompleteMultipartUpload a write of the object size. Only the calls that
// succeed are recorded. A nil recorder returns objects unchanged.
func WrapObjects(objs object.Service, rec Recorder) object.Service {
	if rec == nil || objs == nil {
		return objs
	}
	return &objects{Service: objs, rec: rec}
}

// tiered reports a version whose data is in a remote tier: it reports the
// tier as its storage class.
func tiered(info domain.ObjectInfo) bool {
	switch info.StorageClass {
	case "", domain.StorageClassStandard, domain.StorageClassReducedRedundancy:
		return false
	}
	return true
}

// GetObject implements object.Service.
func (o *objects) GetObject(ctx context.Context, bucket, key string, opts object.GetObjectOptions) (*object.Reader, error) {
	r, err := o.Service.GetObject(ctx, bucket, key, opts)
	if err == nil && r != nil {
		o.rec.RecordRead(bucket, key, r.Length, tiered(r.Info))
	}
	return r, err
}

// PutObject implements object.Service.
func (o *objects) PutObject(ctx context.Context, in object.PutObjectInput) (domain.ObjectInfo, error) {
	info, err := o.Service.PutObject(ctx, in)
	if err == nil {
		o.rec.RecordWrite(in.Bucket, in.Key, info.Size)
	}
	return info, err
}

// CopyObject implements object.Service.
func (o *objects) CopyObject(ctx context.Context, in object.CopyObjectInput) (domain.ObjectInfo, error) {
	info, err := o.Service.CopyObject(ctx, in)
	if err == nil {
		o.rec.RecordRead(in.SrcBucket, in.SrcKey, info.Size, false)
		o.rec.RecordWrite(in.DstBucket, in.DstKey, info.Size)
	}
	return info, err
}

// CompleteMultipartUpload implements object.Service.
func (o *objects) CompleteMultipartUpload(ctx context.Context, in object.CompleteMultipartInput) (domain.ObjectInfo, error) {
	info, err := o.Service.CompleteMultipartUpload(ctx, in)
	if err == nil {
		o.rec.RecordWrite(in.Bucket, in.Key, info.Size)
	}
	return info, err
}
