// Package bucket manages bucket metadata: versioning, policy, lifecycle,
// object lock, encryption, quota, tags, CORS and notification configuration.
// Bucket creation, deletion and listing delegate to the object layer; the
// metadata documents are persisted by a MetadataStore, which also serves the
// object layer as its BucketConfigSource.
package bucket

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/r3n3r0/nexo/internal/clock"
	"github.com/r3n3r0/nexo/internal/domain"
	"github.com/r3n3r0/nexo/internal/service/kms"
	"github.com/r3n3r0/nexo/internal/service/lock"
	"github.com/r3n3r0/nexo/internal/service/object"
	"github.com/r3n3r0/nexo/internal/service/policy"
)

// Deps are the dependencies of the bucket service.
type Deps struct {
	Objects object.Service
	Store   MetadataStore
	// Policy parses and validates bucket policies and decides whether they
	// are public.
	Policy policy.Service
	// PublicAccess, when set, refuses a public bucket policy while the
	// block public access in the reject mode is in effect on the bucket
	// (SetPolicy, policy.ErrPublicPolicyBlocked). Optional.
	PublicAccess policy.PublicAccessBlock
	// Locks serializes the read-modify-write cycles of a bucket's
	// configuration (default: a local locker; pass the deployment's
	// locker so that every node serializes on the same locks).
	Locks lock.Locker
	// KMS validates the default encryption of the buckets (SetEncryption):
	// SSE-S3 and SSE-KMS need a configured KMS, and SSE-KMS an existing
	// key. Nil refuses every default encryption (no KMS).
	KMS    kms.Service
	Clock  clock.Clock
	Logger *slog.Logger
}

// Metadata is the persisted configuration of a bucket
// (.nexo.sys/buckets/<bucket>/.metadata.json). Policy is the raw JSON
// document; Lifecycle, CORS and Notification are the raw XML (or JSON)
// documents, parsed and evaluated by their own packages.
type Metadata struct {
	Name         string            `json:"name"`
	Created      time.Time         `json:"created"`
	Region       string            `json:"region,omitempty"`
	Versioning   domain.Versioning `json:"versioning"`
	ObjectLock   ObjectLockConfig  `json:"objectLock"`
	Policy       json.RawMessage   `json:"policy,omitempty"`
	Lifecycle    []byte            `json:"lifecycle,omitempty"`
	Encryption   EncryptionConfig  `json:"encryption"`
	Quota        Quota             `json:"quota"`
	Tags         map[string]string `json:"tags,omitempty"`
	CORS         []byte            `json:"cors,omitempty"`
	Notification []byte            `json:"notification,omitempty"`
	// Replication is the canonical ReplicationConfiguration document
	// (S-BKT-12), validated by the replication service against the
	// targets of the bucket before it is stored.
	Replication []byte `json:"replication,omitempty"`
	// AccessRules are the access rules of the bucket (docs/10 §10.1),
	// parsed and evaluated by the accessrule package; nil when never set.
	AccessRules *AccessRules `json:"accessRules,omitempty"`
	// BlockPublicAccess blocks the access rules granting everyone ("*")
	// on this bucket (docs/10 §10.1, Global protections).
	BlockPublicAccess bool `json:"blockPublicAccess,omitempty"`
	// Media is the video configuration of the bucket: the rules of the
	// media worker (docs/proposals/video-streaming.md); nil when never
	// set.
	Media *domain.MediaConfig `json:"media,omitempty"`
	// MediaProtection is the download protection of the videos of the
	// bucket (docs/proposals/video-protection.md); nil when never set.
	MediaProtection *domain.MediaProtection `json:"mediaProtection,omitempty"`
	UpdatedAt       time.Time               `json:"updatedAt"`
}

// AccessRules is the stored access rules document of a bucket.
type AccessRules struct {
	// Document is the canonical JSON document of the rules, validated by
	// the accessrule package before it is stored; "[]" for no rule.
	Document json.RawMessage `json:"document"`
	// ETag identifies the content of Document (AccessRulesETag): the
	// If-Match of an atomic replacement.
	ETag      string    `json:"etag"`
	UpdatedAt time.Time `json:"updatedAt"`
	// UpdatedBy names who wrote the rules (an access key or user).
	UpdatedBy string `json:"updatedBy,omitempty"`
}

// AccessConfig is the access configuration of a bucket the evaluation of
// the access rules reads at every request (MetadataStore.AccessConfig).
type AccessConfig struct {
	// Rules are the stored rules, nil when none. They are shared with the
	// cache of the store and must not be modified.
	Rules *AccessRules
	// BlockPublicAccess is the block public access of the bucket.
	BlockPublicAccess bool
	// Policy is the stored bucket policy document, nil when none. It is
	// shared with the cache of the store and must not be modified.
	Policy []byte
}

// AccessRulesChange is the outcome of SetAccessRules.
type AccessRulesChange struct {
	// Previous are the rules replaced ("[]" when there were none).
	Previous AccessRules
	// Current are the rules stored.
	Current AccessRules
}

// SetAccessRulesInput are the parameters of SetAccessRules.
type SetAccessRulesInput struct {
	// Document is the canonical JSON document of the rules ("[]" or empty
	// for none), validated by the caller (accessrule.Service).
	Document json.RawMessage
	// IfMatch, when not empty, is the ETag the current rules must have
	// (domain.ErrPreconditionFailed otherwise); the ETag of a bucket
	// without rules is AccessRulesETag of "[]".
	IfMatch string
	// UpdatedBy names who writes the rules.
	UpdatedBy string
}

// MetadataStore persists the bucket metadata documents behind an
// in-memory cache. A bucket without a document yields the zero Metadata
// (unversioned, no configuration).
type MetadataStore interface {
	object.BucketConfigSource
	// Load returns a copy of the bucket metadata, from the cache when
	// present.
	Load(ctx context.Context, bucket string) (*Metadata, error)
	// Save writes the document atomically (on a majority of the drives)
	// and refreshes the cache.
	Save(ctx context.Context, bucket string, m *Metadata) error
	// Delete removes the document and its cache entry.
	Delete(ctx context.Context, bucket string) error
	// Invalidate drops the cache entry of bucket (every bucket when
	// empty) so that the next Load reads the drives: the hook of the peer
	// notifications sent when another node changes a bucket.
	Invalidate(ctx context.Context, bucket string)
	// AccessConfig returns the access rules, the block public access and
	// the policy of a bucket from the cache (loading the document when
	// missing), without copying the rest of the metadata: the access
	// decisions call it at every request. A missing bucket has none. While
	// the drives cannot answer (domain.ErrReadQuorum), a bucket whose
	// document was dropped by a reload of everything (Invalidate of every
	// bucket) is decided with its last known document.
	AccessConfig(ctx context.Context, bucket string) (AccessConfig, error)
}

// Service manages buckets and their metadata.
type Service interface {
	// Create, Get, List and Delete delegate to object.Service and keep the
	// bucket metadata store in sync.
	Create(ctx context.Context, in CreateInput) (*domain.Bucket, error)
	Get(ctx context.Context, name string) (*domain.BucketInfo, error)
	List(ctx context.Context, in ListInput) ([]domain.BucketInfo, error)
	// ListPage returns a page of the buckets in name order (ListBuckets
	// with max-buckets and continuation-token); an invalid token or page
	// size fails with domain.ErrInvalidArgument.
	ListPage(ctx context.Context, in ListPageInput) (ListPageResult, error)
	Delete(ctx context.Context, name string, opts DeleteOptions) error

	GetVersioning(ctx context.Context, name string) (domain.Versioning, error)
	SetVersioning(ctx context.Context, name string, v domain.Versioning) error

	// GetPolicy returns the bucket policy document as raw JSON, or
	// domain.ErrPolicyNotFound when none is set.
	GetPolicy(ctx context.Context, name string) (json.RawMessage, error)
	// SetPolicy validates the document with the policy engine's bucket
	// policy rules (policy.Service.ParseBucketPolicy: S3 MalformedPolicy
	// errors wrapping domain.ErrInvalidArgument) and stores it as given.
	SetPolicy(ctx context.Context, name string, policy json.RawMessage) error
	DeletePolicy(ctx context.Context, name string) error
	// IsPublic reports whether the bucket policy grants access to everyone
	// (S3 GetBucketPolicyStatus). A bucket without a policy returns
	// domain.ErrPolicyNotFound (S3 NoSuchBucketPolicy).
	IsPublic(ctx context.Context, name string) (bool, error)

	// Lifecycle, CORS and Notification configurations are stored as their
	// canonical XML documents; parsing and evaluation live in the ilm and
	// event packages. A missing configuration returns domain.ErrNotFound-like
	// sentinels: ErrPolicyNotFound is reused for "no configuration".
	GetLifecycle(ctx context.Context, name string) ([]byte, error)
	SetLifecycle(ctx context.Context, name string, xmlDoc []byte) error
	DeleteLifecycle(ctx context.Context, name string) error

	// GetReplication returns the replication configuration of a bucket
	// (S3 ReplicationConfigurationNotFoundError when none). SetReplication
	// stores a document the replication service validated: the bucket must
	// have versioning enabled (S3 InvalidRequest), which then cannot be
	// suspended while the configuration is there (InvalidBucketState).
	GetReplication(ctx context.Context, name string) ([]byte, error)
	SetReplication(ctx context.Context, name string, xmlDoc []byte) error
	DeleteReplication(ctx context.Context, name string) error

	// GetObjectLock returns the object lock configuration of a bucket
	// created with object locking (S3 ObjectLockConfigurationNotFoundError
	// otherwise).
	GetObjectLock(ctx context.Context, name string) (ObjectLockConfig, error)
	// SetObjectLock sets the object lock configuration and default
	// retention of a bucket. Object locking is enabled at the creation of
	// a bucket (CreateInput.ObjectLock) or later on a bucket whose
	// versioning is Enabled (S3 InvalidBucketState otherwise), and stays
	// enabled.
	SetObjectLock(ctx context.Context, name string, cfg ObjectLockConfig) error

	// GetEncryption returns the default encryption of a bucket (S3
	// ServerSideEncryptionConfigurationNotFoundError when none).
	GetEncryption(ctx context.Context, name string) (EncryptionConfig, error)
	// SetEncryption sets the default encryption of a bucket (S-BKT-11),
	// applied by the object layer to the writes that ask for none. It
	// needs a configured KMS (domain.ErrKMSNotConfigured, S3
	// NotImplemented) and, for aws:kms with a key id, an existing key
	// (domain.ErrKMSKeyNotFound, S3 KMS.NotFoundException).
	SetEncryption(ctx context.Context, name string, cfg EncryptionConfig) error
	DeleteEncryption(ctx context.Context, name string) error

	GetQuota(ctx context.Context, name string) (Quota, error)
	// SetQuota stores the quota and returns it normalized: a positive size
	// without a type is a hard quota, a zero size clears the quota.
	SetQuota(ctx context.Context, name string, q Quota) (Quota, error)

	// GetTags returns the bucket tags (S3 NoSuchTagSet when none).
	GetTags(ctx context.Context, name string) (map[string]string, error)
	// SetTags replaces the bucket tags, validated with the S3 rules: at
	// most 50 tags, keys of 1-128 and values of 0-256 Unicode characters,
	// no key in the reserved "aws:" namespace (S3 InvalidTag, BadRequest).
	SetTags(ctx context.Context, name string, tags map[string]string) error
	DeleteTags(ctx context.Context, name string) error

	// GetCORS returns the CORS configuration as stored (S3
	// NoSuchCORSConfiguration when none).
	GetCORS(ctx context.Context, name string) ([]byte, error)
	// SetCORS validates a CORSConfiguration document (domain
	// CORSConfiguration.Validate: 1-100 rules, ...) and stores it.
	SetCORS(ctx context.Context, name string, xmlDoc []byte) error
	DeleteCORS(ctx context.Context, name string) error
	// GetCORSConfig returns the parsed CORS configuration of a bucket,
	// evaluated by the S3 API for the cross-origin requests (S3
	// NoSuchCORSConfiguration, wrapping domain.ErrPolicyNotFound, when
	// none).
	GetCORSConfig(ctx context.Context, name string) (domain.CORSConfiguration, error)

	GetNotification(ctx context.Context, name string) ([]byte, error)
	SetNotification(ctx context.Context, name string, xmlDoc []byte) error

	// GetMedia returns the video configuration of a bucket (NoSuchMediaConfiguration,
	// wrapping domain.ErrPolicyNotFound, when none).
	GetMedia(ctx context.Context, name string) (domain.MediaConfig, error)
	// SetMedia validates (domain.MediaConfig.Validate) and stores the
	// video configuration of a bucket; no rule removes it.
	SetMedia(ctx context.Context, name string, cfg domain.MediaConfig) error
	DeleteMedia(ctx context.Context, name string) error
	// GetMediaProtection returns the download protection of the videos
	// of a bucket: disabled when never set.
	GetMediaProtection(ctx context.Context, name string) (domain.MediaProtection, error)
	// SetMediaProtection validates (domain.MediaProtection.Validate) and
	// stores the protection of a bucket.
	SetMediaProtection(ctx context.Context, name string, p domain.MediaProtection) error

	// GetAccessRules returns the access rules document of a bucket; a
	// bucket without rules returns the document "[]" with its ETag.
	GetAccessRules(ctx context.Context, name string) (AccessRules, error)
	// SetAccessRules replaces the access rules of a bucket atomically,
	// under the configuration lock, and returns the rules it replaced and
	// those it stored (with the new ETag). in.IfMatch, when set, must be
	// the ETag of the current rules (domain.ErrPreconditionFailed
	// otherwise). The document is stored as given: the accessrule package
	// validates it.
	SetAccessRules(ctx context.Context, name string, in SetAccessRulesInput) (AccessRulesChange, error)
	// GetBlockPublicAccess reports the block public access of a bucket.
	GetBlockPublicAccess(ctx context.Context, name string) (bool, error)
	// SetBlockPublicAccess turns the block public access of a bucket on
	// or off.
	SetBlockPublicAccess(ctx context.Context, name string, on bool) error

	// Invalidate drops the cached metadata of a bucket (every bucket when
	// name is empty); see MetadataStore.Invalidate.
	Invalidate(ctx context.Context, name string)
}

// CreateInput are the parameters of Create.
type CreateInput struct {
	Name   string
	Region string
	// ObjectLock enables object locking (and versioning) at creation.
	ObjectLock bool
}

// ListInput are the parameters of List.
type ListInput struct {
	// Prefix filters bucket names.
	Prefix string
	// WithUsage fills in the usage counters (objects, versions, delete
	// markers, size) with a walk of every bucket: slower.
	WithUsage bool
}

// MaxListBuckets is the largest page of ListPage (max-buckets of S3).
const MaxListBuckets = 10000

// ListPageInput are the parameters of ListPage.
type ListPageInput struct {
	// Prefix filters bucket names.
	Prefix string
	// MaxBuckets bounds the page, 1..MaxListBuckets; 0 returns every
	// bucket after the token.
	MaxBuckets int
	// ContinuationToken resumes the listing after the page that returned
	// it (opaque).
	ContinuationToken string
}

// ListPageResult is a page of ListPage.
type ListPageResult struct {
	Buckets []domain.BucketInfo
	// ContinuationToken resumes the listing; empty on the last page.
	ContinuationToken string
}

// DeleteOptions tunes Delete.
type DeleteOptions struct {
	// Force deletes the bucket even when it is not empty.
	Force bool
}

// RetentionMode is the object lock retention mode.
type RetentionMode = domain.RetentionMode

// Retention modes.
const (
	RetentionGovernance = domain.RetentionGovernance
	RetentionCompliance = domain.RetentionCompliance
)

// ObjectLockConfig is the bucket object lock configuration.
type ObjectLockConfig struct {
	Enabled bool
	// Mode, Days and Years define the default retention; zero means none.
	Mode  RetentionMode
	Days  int
	Years int
}

// EncryptionConfig is the default bucket encryption.
type EncryptionConfig struct {
	// Algorithm is "AES256" (SSE-S3) or "aws:kms" (SSE-KMS).
	Algorithm string
	// KMSKeyID is the key for SSE-KMS.
	KMSKeyID string
}

// QuotaType is the quota enforcement type.
type QuotaType string

// Quota types.
const (
	// QuotaHard rejects writes beyond the limit.
	QuotaHard QuotaType = "hard"
)

// Quota is the bucket storage quota; Size 0 disables it.
type Quota struct {
	Type QuotaType
	// Size is the limit in bytes.
	Size uint64
}
