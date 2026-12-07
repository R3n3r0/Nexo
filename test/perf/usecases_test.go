// Package perf_test measures the use cases of Nexo end to end: a server
// started in-process (internal/testutil) driven by real clients over the
// loopback, as the integration tests do (aws-sdk-go-v2 for S3, plain HTTP
// for the players, the shares and the websites).
//
// Every benchmark reports, next to ns/op (and MB/s for the transfers), the
// median and the 99th percentile of the latency of one operation
// (p50-ms, p99-ms). The deployment modes come from NEXO_PERF_MODES
// (comma-separated snsd, snmd, cluster; default snsd,snmd): the cluster
// (4 nodes x 2 drives in the test process) shares the CPU of the machine
// with the client and measures the overhead of the internode RPC, not a
// real cluster. docs/bench/usecases.md describes the cases and how to
// compare two runs with benchstat.
//
// The datasets are small (at most a few hundred MiB per mode): the writes
// overwrite a bounded set of keys, so a long -benchtime does not fill the
// disk.
package perf_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"golang.org/x/sync/errgroup"

	"github.com/r3n3r0/nexo/internal/service/bucket"
	"github.com/r3n3r0/nexo/internal/service/distribution"
	"github.com/r3n3r0/nexo/internal/service/iam"
	"github.com/r3n3r0/nexo/internal/testutil"
)

// Deployment modes (NEXO_PERF_MODES).
const (
	modeSNSD    = "snsd"
	modeSNMD    = "snmd"
	modeCluster = "cluster"
)

const (
	kib = 1 << 10
	mib = 1 << 20
)

// keySpace bounds the keys a write benchmark overwrites.
const keySpace = 1000

// modes returns the deployment modes to measure.
func modes(b *testing.B) []string {
	raw := os.Getenv("NEXO_PERF_MODES")
	if raw == "" {
		return []string{modeSNSD, modeSNMD}
	}
	var out []string
	for _, m := range strings.Split(raw, ",") {
		switch m = strings.TrimSpace(strings.ToLower(m)); m {
		case modeSNSD, modeSNMD, modeCluster:
			out = append(out, m)
		case "":
		default:
			b.Fatalf("NEXO_PERF_MODES: unknown mode %q (snsd, snmd, cluster)", m)
		}
	}
	return out
}

// deployment is a running server with a root S3 client.
type deployment struct {
	srv  *testutil.Server
	root *s3.Client
	http *http.Client
	ctx  context.Context
}

// start starts a deployment of the given mode for the benchmark.
func start(b *testing.B, mode string, opts ...testutil.Option) *deployment {
	b.Helper()
	opts = append([]testutil.Option{testutil.Quiet()}, opts...)
	var srv *testutil.Server
	switch mode {
	case modeSNMD:
		srv = testutil.StartServer(b, append(opts, testutil.Drives(4))...)
	case modeCluster:
		srv = testutil.StartCluster(b, 4, 2, opts...)
	default:
		srv = testutil.StartServer(b, opts...)
	}
	d := &deployment{srv: srv, ctx: context.Background(), http: newHTTPClient(nil)}
	d.root = d.client(srv.RootUser, srv.RootPassword)
	return d
}

// newHTTPClient returns a client keeping enough idle connections for the
// parallel benchmarks (the default keeps 2 per host and the others would
// measure the TCP handshakes).
func newHTTPClient(jar http.CookieJar) *http.Client {
	tr, _ := http.DefaultTransport.(*http.Transport)
	tr = tr.Clone()
	tr.MaxIdleConns, tr.MaxIdleConnsPerHost = 256, 256
	return &http.Client{Timeout: 2 * time.Minute, Transport: tr, Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// client returns a path-style S3 client signing with the given credentials.
func (d *deployment) client(accessKey, secretKey string) *s3.Client {
	cfg := aws.Config{
		Region:           d.srv.Config.Region,
		Credentials:      credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
		HTTPClient:       newHTTPClient(nil),
		RetryMaxAttempts: 1,
	}
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(d.srv.S3URL)
		o.UsePathStyle = true
	})
}

// mkBucket creates a bucket as root.
func (d *deployment) mkBucket(b *testing.B, name string) {
	b.Helper()
	_, err := d.root.CreateBucket(d.ctx, &s3.CreateBucketInput{Bucket: aws.String(name)})
	check(b, err, "create bucket %s", name)
}

// put stores an object as root.
func (d *deployment) put(c *s3.Client, bucket, key string, body []byte) error {
	_, err := c.PutObject(d.ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(body)})
	return err
}

// get reads an object and discards its body.
func (d *deployment) get(c *s3.Client, in *s3.GetObjectInput) error {
	out, err := c.GetObject(d.ctx, in)
	if err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, out.Body)
	return errors.Join(err, out.Body.Close())
}

// fill stores count objects of size bytes named by key(i), 16 at a time.
func (d *deployment) fill(b *testing.B, bucket string, count, size int, key func(i int) string) {
	b.Helper()
	body := payload(size)
	var g errgroup.Group
	g.SetLimit(16)
	for i := range count {
		g.Go(func() error { return d.put(d.root, bucket, key(i), body) })
	}
	check(b, g.Wait(), "fill %s", bucket)
}

// getURL sends a GET with the plain client and discards the body; it
// returns the body when keep is set.
func (d *deployment) getURL(c *http.Client, raw, host string, keep bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(d.ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	if host != "" {
		req.Host = host
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET %s: %s: %s", raw, resp.Status, body)
	}
	if keep {
		return io.ReadAll(resp.Body)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return nil, err
}

// payload returns size pseudo-random bytes (incompressible, as most of the
// stored data).
func payload(size int) []byte {
	r := rand.New(rand.NewPCG(uint64(size), 42)) // #nosec G404 -- test data, not a secret
	out := make([]byte, size)
	for i := range out {
		out[i] = byte(r.Uint32())
	}
	return out
}

func check(b *testing.B, err error, format string, args ...any) {
	b.Helper()
	if err != nil {
		b.Fatalf("%s: %v", fmt.Sprintf(format, args...), err)
	}
}

// latencies collects the latency of every operation of a run.
type latencies struct {
	mu sync.Mutex
	d  []time.Duration
}

func (l *latencies) add(d time.Duration) {
	l.mu.Lock()
	l.d = append(l.d, d)
	l.mu.Unlock()
}

// report adds the median and the 99th percentile to the results.
func (l *latencies) report(b *testing.B) {
	if len(l.d) == 0 {
		return
	}
	slices.Sort(l.d)
	at := func(p float64) float64 {
		return float64(l.d[int(p*float64(len(l.d)-1))].Microseconds()) / 1000
	}
	b.ReportMetric(at(0.50), "p50-ms")
	b.ReportMetric(at(0.99), "p99-ms")
}

// serial runs op b.N times, one at a time, timing each call.
func serial(b *testing.B, op func(i int) error) {
	b.Helper()
	var lat latencies
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		t0 := time.Now()
		if err := op(i); err != nil {
			b.Fatal(err)
		}
		lat.add(time.Since(t0))
	}
	b.StopTimer()
	lat.report(b)
}

// parallel runs op b.N times from 4 x GOMAXPROCS goroutines (the clients
// of a busy server), reporting the operations per second too.
func parallel(b *testing.B, op func(i int) error) {
	b.Helper()
	var (
		lat  latencies
		next atomic.Int64
		fail atomic.Pointer[error]
	)
	b.SetParallelism(4)
	b.ResetTimer()
	t0 := time.Now()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			i := int(next.Add(1))
			start := time.Now()
			if err := op(i); err != nil {
				fail.CompareAndSwap(nil, &err)
				return
			}
			lat.add(time.Since(start))
		}
	})
	elapsed := time.Since(t0)
	b.StopTimer()
	if err := fail.Load(); err != nil {
		b.Fatal(*err)
	}
	lat.report(b)
	b.ReportMetric(float64(b.N)/elapsed.Seconds(), "ops/s")
}

// BenchmarkUseCases measures every use case in every deployment mode:
//
//	go test -run '^$' -bench UseCases -benchtime 3s ./test/perf/
//	go test -run '^$' -bench 'UseCases/snmd/Listing' ./test/perf/
func BenchmarkUseCases(b *testing.B) {
	cases := []struct {
		name string
		fn   func(b *testing.B, d *deployment)
	}{
		{"SmallObjects", benchSmallObjects},
		{"Transfers", benchTransfers},
		{"Multipart", benchMultipart},
		{"Listing", benchListing},
		{"Versioning", benchVersioning},
		{"Authorization", benchAuthorization},
		{"Quota", benchQuota},
		{"Mixed", benchMixed},
		{"VideoStreaming", benchVideoStreaming},
		{"Website", benchWebsite},
	}
	for _, mode := range modes(b) {
		b.Run(mode, func(b *testing.B) {
			d := start(b, mode)
			for _, c := range cases {
				b.Run(c.name, func(b *testing.B) { c.fn(b, d) })
			}
		})
	}
}

// benchSmallObjects: the objects of a web application (thumbnails, JSON
// documents, avatars) of 4 KiB: PUT, GET, HEAD and DELETE one at a time,
// and GET under concurrency.
func benchSmallObjects(b *testing.B, d *deployment) {
	const bkt = "small"
	d.mkBucket(b, bkt)
	body := payload(4 * kib)
	key := func(i int) string { return fmt.Sprintf("obj/%04d", i%keySpace) }
	d.fill(b, bkt, keySpace, len(body), key)

	b.Run("put-4KiB", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		serial(b, func(i int) error { return d.put(d.root, bkt, key(i), body) })
	})
	b.Run("get-4KiB", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		serial(b, func(i int) error {
			return d.get(d.root, &s3.GetObjectInput{Bucket: aws.String(bkt), Key: aws.String(key(i))})
		})
	})
	b.Run("head", func(b *testing.B) {
		serial(b, func(i int) error {
			_, err := d.root.HeadObject(d.ctx, &s3.HeadObjectInput{Bucket: aws.String(bkt), Key: aws.String(key(i))})
			return err
		})
	})
	b.Run("delete", func(b *testing.B) {
		var lat latencies
		for i := 0; b.Loop(); i++ {
			b.StopTimer()
			k := fmt.Sprintf("del/%04d", i%keySpace)
			check(b, d.put(d.root, bkt, k, body), "put %s", k)
			b.StartTimer()
			t0 := time.Now()
			_, err := d.root.DeleteObject(d.ctx, &s3.DeleteObjectInput{Bucket: aws.String(bkt), Key: aws.String(k)})
			check(b, err, "delete %s", k)
			lat.add(time.Since(t0))
		}
		lat.report(b)
	})
	b.Run("get-4KiB-parallel", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		parallel(b, func(i int) error {
			return d.get(d.root, &s3.GetObjectInput{Bucket: aws.String(bkt), Key: aws.String(key(i))})
		})
	})
	b.Run("put-4KiB-parallel", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		parallel(b, func(i int) error { return d.put(d.root, bkt, key(i), body) })
	})
}

// benchTransfers: documents and media files of 1 MiB and 32 MiB written and
// read whole, and the 1 MiB ranges a player or a resumed download asks
// for (the seek in a video).
func benchTransfers(b *testing.B, d *deployment) {
	const bkt = "transfers"
	d.mkBucket(b, bkt)
	for _, size := range []int{1 * mib, 32 * mib} {
		body := payload(size)
		name := fmt.Sprintf("%dMiB", size/mib)
		key := func(i int) string { return fmt.Sprintf("%s/%d", name, i%4) }
		d.fill(b, bkt, 4, size, key)
		b.Run("put-"+name, func(b *testing.B) {
			b.SetBytes(int64(size))
			serial(b, func(i int) error { return d.put(d.root, bkt, key(i), body) })
		})
		b.Run("get-"+name, func(b *testing.B) {
			b.SetBytes(int64(size))
			serial(b, func(i int) error {
				return d.get(d.root, &s3.GetObjectInput{Bucket: aws.String(bkt), Key: aws.String(key(i))})
			})
		})
	}
	b.Run("get-range-1MiB-of-32MiB", func(b *testing.B) {
		b.SetBytes(mib)
		r := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- offsets of a benchmark
		serial(b, func(i int) error {
			off := r.IntN(31) * mib
			return d.get(d.root, &s3.GetObjectInput{Bucket: aws.String(bkt), Key: aws.String(fmt.Sprintf("32MiB/%d", i%4)),
				Range: aws.String(fmt.Sprintf("bytes=%d-%d", off, off+mib-1))})
		})
	})
	b.Run("get-1MiB-parallel", func(b *testing.B) {
		b.SetBytes(mib)
		parallel(b, func(i int) error {
			return d.get(d.root, &s3.GetObjectInput{Bucket: aws.String(bkt), Key: aws.String(fmt.Sprintf("1MiB/%d", i%4))})
		})
	})
}

// benchMultipart: a backup or a large upload from a client: 32 MiB in 4
// parts of 8 MiB sent at the same time, then completed.
func benchMultipart(b *testing.B, d *deployment) {
	const (
		bkt      = "multipart"
		parts    = 4
		partSize = 8 * mib
	)
	d.mkBucket(b, bkt)
	body := payload(partSize)
	b.Run("upload-32MiB-4x8MiB", func(b *testing.B) {
		b.SetBytes(parts * partSize)
		serial(b, func(i int) error {
			key := fmt.Sprintf("backup/%d", i%4)
			up, err := d.root.CreateMultipartUpload(d.ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(bkt), Key: aws.String(key)})
			if err != nil {
				return err
			}
			done := make([]types.CompletedPart, parts)
			var g errgroup.Group
			for p := range parts {
				g.Go(func() error {
					out, err := d.root.UploadPart(d.ctx, &s3.UploadPartInput{Bucket: aws.String(bkt), Key: aws.String(key),
						UploadId: up.UploadId, PartNumber: aws.Int32(int32(p + 1)), Body: bytes.NewReader(body)}) // #nosec G115 -- 4 parts
					if err != nil {
						return err
					}
					done[p] = types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(int32(p + 1))} // #nosec G115 -- 4 parts
					return nil
				})
			}
			if err := g.Wait(); err != nil {
				return err
			}
			_, err = d.root.CompleteMultipartUpload(d.ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String(bkt), Key: aws.String(key),
				UploadId: up.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: done}})
			return err
		})
	})
}

// benchListing: browsing a bucket of 2000 objects in 20 folders, as the
// console and the sync tools do: one page of 1000 keys, the folders of the
// root, the content of a folder, and every key page by page (keys/s).
func benchListing(b *testing.B, d *deployment) {
	const (
		bkt     = "listing"
		folders = 20
		perDir  = 100
	)
	d.mkBucket(b, bkt)
	d.fill(b, bkt, folders*perDir, kib, func(i int) string {
		return fmt.Sprintf("folder-%02d/file-%03d.dat", i/perDir, i%perDir)
	})
	list := func(in *s3.ListObjectsV2Input, wantKeys, wantPrefixes int) error {
		out, err := d.root.ListObjectsV2(d.ctx, in)
		if err != nil {
			return err
		}
		if len(out.Contents) != wantKeys || len(out.CommonPrefixes) != wantPrefixes {
			return fmt.Errorf("listed %d keys and %d prefixes, want %d and %d", len(out.Contents), len(out.CommonPrefixes), wantKeys, wantPrefixes)
		}
		return nil
	}
	b.Run("page-1000-keys", func(b *testing.B) {
		serial(b, func(int) error { return list(&s3.ListObjectsV2Input{Bucket: aws.String(bkt)}, 1000, 0) })
		b.ReportMetric(1000*float64(b.N)/b.Elapsed().Seconds(), "keys/s")
	})
	b.Run("root-folders", func(b *testing.B) {
		serial(b, func(int) error {
			return list(&s3.ListObjectsV2Input{Bucket: aws.String(bkt), Delimiter: aws.String("/")}, 0, folders)
		})
	})
	b.Run("one-folder", func(b *testing.B) {
		serial(b, func(i int) error {
			return list(&s3.ListObjectsV2Input{Bucket: aws.String(bkt), Delimiter: aws.String("/"),
				Prefix: aws.String(fmt.Sprintf("folder-%02d/", i%folders))}, perDir, 0)
		})
	})
	b.Run("all-keys-paginated", func(b *testing.B) {
		serial(b, func(int) error {
			n := 0
			p := s3.NewListObjectsV2Paginator(d.root, &s3.ListObjectsV2Input{Bucket: aws.String(bkt), MaxKeys: aws.Int32(500)})
			for p.HasMorePages() {
				out, err := p.NextPage(d.ctx)
				if err != nil {
					return err
				}
				n += len(out.Contents)
			}
			if n != folders*perDir {
				return fmt.Errorf("listed %d keys, want %d", n, folders*perDir)
			}
			return nil
		})
		b.ReportMetric(folders*perDir*float64(b.N)/b.Elapsed().Seconds(), "keys/s")
	})
}

// benchVersioning: a versioned bucket (backups, documents with history):
// every write adds a version, the reads of an older version by id and the
// listing of the versions of a prefix.
func benchVersioning(b *testing.B, d *deployment) {
	const bkt = "versioned"
	d.mkBucket(b, bkt)
	_, err := d.root.PutBucketVersioning(d.ctx, &s3.PutBucketVersioningInput{Bucket: aws.String(bkt),
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}})
	check(b, err, "enable versioning")
	body := payload(4 * kib)
	// The keys rotate: at most a few versions per key whatever b.N, far
	// from the limit on the versions of a key.
	key := func(i int) string { return fmt.Sprintf("doc/%04d", i%keySpace) }
	var first []string
	for i := range 100 {
		out, err := d.root.PutObject(d.ctx, &s3.PutObjectInput{Bucket: aws.String(bkt), Key: aws.String(key(i)), Body: bytes.NewReader(body)})
		check(b, err, "put")
		first = append(first, aws.ToString(out.VersionId))
		check(b, d.put(d.root, bkt, key(i), body), "put")
	}

	b.Run("put-version-4KiB", func(b *testing.B) {
		b.SetBytes(int64(len(body)))
		serial(b, func(i int) error { return d.put(d.root, bkt, key(i), body) })
	})
	b.Run("get-old-version", func(b *testing.B) {
		serial(b, func(i int) error {
			return d.get(d.root, &s3.GetObjectInput{Bucket: aws.String(bkt), Key: aws.String(key(i % 100)), VersionId: aws.String(first[i%100])})
		})
	})
	b.Run("list-versions", func(b *testing.B) {
		serial(b, func(int) error {
			_, err := d.root.ListObjectVersions(d.ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(bkt), Prefix: aws.String("doc/00"), MaxKeys: aws.Int32(1000)})
			return err
		})
	})
}

// readOnlyPolicy lets a user read one bucket, from the loopback only: a
// policy with a condition, as the application users have.
const readOnlyPolicy = `{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Action": ["s3:GetObject", "s3:ListBucket"], "Resource": ["arn:aws:s3:::shared", "arn:aws:s3:::shared/*"],
     "Condition": {"IpAddress": {"aws:SourceIp": ["127.0.0.0/8", "::1/128"]}}},
    {"Effect": "Deny", "Action": "s3:GetObject", "Resource": "arn:aws:s3:::shared/private/*"}
  ]
}`

// benchAuthorization: the same 4 KiB GET by every kind of caller: the root
// user, an IAM user whose policy has conditions and a Deny, a presigned
// URL (a share link) and an anonymous reader allowed by a public bucket
// policy. The difference from root is the cost of the authorization.
func benchAuthorization(b *testing.B, d *deployment) {
	const bkt = "shared"
	d.mkBucket(b, bkt)
	key := func(i int) string { return fmt.Sprintf("public/%03d", i%100) }
	d.fill(b, bkt, 100, 4*kib, key)

	pol, err := d.srv.Policies.Parse(d.ctx, []byte(readOnlyPolicy))
	check(b, err, "parse policy")
	check(b, d.srv.Policies.SetPolicy(d.ctx, "perf-read", pol), "set policy")
	_, err = d.srv.IAM.CreateUser(d.ctx, iam.CreateUserInput{AccessKey: "perfreader", SecretKey: "perfreader-secret", PolicyNames: []string{"perf-read"}})
	check(b, err, "create user")
	user := d.client("perfreader", "perfreader-secret")

	public := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::%s/public/*"}]}`, bkt)
	_, err = d.root.PutBucketPolicy(d.ctx, &s3.PutBucketPolicyInput{Bucket: aws.String(bkt), Policy: aws.String(public)})
	check(b, err, "put bucket policy")

	presigner := s3.NewPresignClient(d.root)
	links := make([]string, 100)
	for i := range links {
		req, err := presigner.PresignGetObject(d.ctx, &s3.GetObjectInput{Bucket: aws.String(bkt), Key: aws.String(key(i))},
			s3.WithPresignExpires(time.Hour))
		check(b, err, "presign")
		links[i] = req.URL
	}

	get := func(c *s3.Client) func(i int) error {
		return func(i int) error {
			return d.get(c, &s3.GetObjectInput{Bucket: aws.String(bkt), Key: aws.String(key(i))})
		}
	}
	b.Run("root", func(b *testing.B) { serial(b, get(d.root)) })
	b.Run("iam-user-policy", func(b *testing.B) { serial(b, get(user)) })
	b.Run("presigned-url", func(b *testing.B) {
		serial(b, func(i int) error { _, err := d.getURL(d.http, links[i%len(links)], "", false); return err })
	})
	b.Run("anonymous-bucket-policy", func(b *testing.B) {
		serial(b, func(i int) error {
			_, err := d.getURL(d.http, d.srv.S3URL+"/"+bkt+"/"+key(i), "", false)
			return err
		})
	})
	b.Run("iam-user-policy-parallel", func(b *testing.B) { parallel(b, get(user)) })
}

// benchQuota: the writes of a tenant whose bucket has a hard quota, which
// checks the usage of the bucket before every write, against a bucket
// without quota.
func benchQuota(b *testing.B, d *deployment) {
	body := payload(4 * kib)
	key := func(i int) string { return fmt.Sprintf("obj/%04d", i%keySpace) }
	d.mkBucket(b, "noquota")
	d.mkBucket(b, "tenant")
	_, err := d.srv.Buckets.SetQuota(d.ctx, "tenant", bucket.Quota{Type: bucket.QuotaHard, Size: 1 << 30})
	check(b, err, "set quota")
	b.Run("put-4KiB-no-quota", func(b *testing.B) {
		serial(b, func(i int) error { return d.put(d.root, "noquota", key(i), body) })
	})
	b.Run("put-4KiB-hard-quota", func(b *testing.B) {
		serial(b, func(i int) error { return d.put(d.root, "tenant", key(i), body) })
	})
	b.Run("put-4KiB-hard-quota-parallel", func(b *testing.B) {
		parallel(b, func(i int) error { return d.put(d.root, "tenant", key(i), body) })
	})
}

// benchMixed: the mixed workload of warp mixed (docs/bench): 45% GET, 30%
// HEAD, 15% PUT and 10% DELETE of objects from 1 KiB to 256 KiB, from
// concurrent clients.
func benchMixed(b *testing.B, d *deployment) {
	const bkt = "mixed"
	d.mkBucket(b, bkt)
	sizes := []int{1 * kib, 16 * kib, 64 * kib, 256 * kib}
	bodies := make([][]byte, len(sizes))
	for i, s := range sizes {
		bodies[i] = payload(s)
	}
	key := func(i int) string { return fmt.Sprintf("m/%04d", i%keySpace) }
	for i := range keySpace {
		check(b, d.put(d.root, bkt, key(i), bodies[i%len(bodies)]), "fill")
	}
	b.Run("45get-30head-15put-10delete", func(b *testing.B) {
		parallel(b, func(i int) error {
			// The operation and the key come from i: the same sequence in
			// every run.
			k := key(int(uint32(i) * 2654435761 % keySpace)) // #nosec G115 -- i > 0
			var err error
			switch op := i % 20; {
			case op < 9:
				err = d.get(d.root, &s3.GetObjectInput{Bucket: aws.String(bkt), Key: aws.String(k)})
			case op < 15:
				_, err = d.root.HeadObject(d.ctx, &s3.HeadObjectInput{Bucket: aws.String(bkt), Key: aws.String(k)})
			case op < 18:
				err = d.put(d.root, bkt, k, bodies[i%len(bodies)])
			default:
				_, err = d.root.DeleteObject(d.ctx, &s3.DeleteObjectInput{Bucket: aws.String(bkt), Key: aws.String(k)})
			}
			// A key deleted by another client is a normal outcome.
			if err != nil && strings.Contains(err.Error(), "NotFound") || err != nil && strings.Contains(err.Error(), "NoSuchKey") {
				return nil
			}
			return err
		})
	})
}

// console is an Admin API session.
type console struct {
	d      *deployment
	client *http.Client
	csrf   string
}

// login opens a console session as root.
func (d *deployment) login(b *testing.B) *console {
	b.Helper()
	jar, err := cookiejar.New(nil)
	check(b, err, "cookie jar")
	c := &console{d: d, client: newHTTPClient(jar)}
	var out struct {
		CSRFToken string `json:"csrfToken"`
	}
	c.call(b, http.MethodPost, "/auth/login", fmt.Sprintf(`{"accessKey":%q,"secretKey":%q}`, d.srv.RootUser, d.srv.RootPassword), &out)
	c.csrf = out.CSRFToken
	return c
}

// call sends an Admin API request and decodes its JSON answer into out.
func (c *console) call(b *testing.B, method, path, body string, out any) {
	b.Helper()
	req, err := http.NewRequestWithContext(c.d.ctx, method, c.d.srv.ConsoleURL+"/api/v1"+path, strings.NewReader(body))
	check(b, err, "request")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", c.csrf)
	resp, err := c.client.Do(req)
	check(b, err, "%s %s", method, path)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	check(b, err, "read %s", path)
	if resp.StatusCode >= 300 {
		b.Fatalf("%s %s: %s: %s", method, path, resp.Status, raw)
	}
	if out != nil {
		check(b, json.Unmarshal(raw, out), "decode %s", path)
	}
}

var mapURI = regexp.MustCompile(`#EXT-X-MAP:URI="([^"]+)"`)

// uris returns the URI lines of a playlist.
func uris(playlist []byte) []string {
	var out []string
	for _, line := range strings.Split(string(playlist), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

// benchVideoStreaming: a player watching a video through a stream share
// (HLS packaged on the fly from the MP4): the master playlist, the media
// playlist, the init segment and every media segment, without
// credentials. One operation is a whole playback; "segment" is one
// segment, the steady state of a long video; "viewers-parallel" are
// concurrent players.
func benchVideoStreaming(b *testing.B, d *deployment) {
	video, err := os.ReadFile(filepath.Join("..", "..", "internal", "service", "media", "testdata", "h264_aac.mp4"))
	check(b, err, "read the video fixture")
	const bkt = "videos"
	d.mkBucket(b, bkt)
	check(b, d.put(d.root, bkt, "trailer.mp4", video), "put video")
	var share struct {
		URL string `json:"url"`
	}
	d.login(b).call(b, http.MethodPost, "/buckets/"+bkt+"/objects/share", `{"key":"trailer.mp4","stream":true,"expiresIn":86400}`, &share)
	master, err := url.Parse(share.URL)
	check(b, err, "share URL")

	// The URLs a player fetches, resolved once.
	raw, err := d.getURL(d.http, master.String(), "", true)
	check(b, err, "master playlist")
	media := master.ResolveReference(mustParse(b, uris(raw)[0]))
	raw, err = d.getURL(d.http, media.String(), "", true)
	check(b, err, "media playlist")
	m := mapURI.FindSubmatch(raw)
	if m == nil {
		b.Fatalf("no init segment in %s", raw)
	}
	segments := []string{media.ResolveReference(mustParse(b, string(m[1]))).String()}
	for _, s := range uris(raw) {
		segments = append(segments, media.ResolveReference(mustParse(b, s)).String())
	}

	play := func() (int64, error) {
		var n int64
		for _, u := range append([]string{master.String(), media.String()}, segments...) {
			body, err := d.getURL(d.http, u, "", true)
			if err != nil {
				return n, err
			}
			n += int64(len(body))
		}
		return n, nil
	}
	size, err := play()
	check(b, err, "play")
	b.Run("full-playback", func(b *testing.B) {
		b.SetBytes(size)
		serial(b, func(int) error { _, err := play(); return err })
	})
	b.Run("segment", func(b *testing.B) {
		serial(b, func(i int) error {
			_, err := d.getURL(d.http, segments[1+i%(len(segments)-1)], "", false)
			return err
		})
	})
	b.Run("viewers-parallel", func(b *testing.B) {
		b.SetBytes(size)
		parallel(b, func(int) error { _, err := play(); return err })
	})
}

func mustParse(b *testing.B, raw string) *url.URL {
	b.Helper()
	u, err := url.Parse(raw)
	check(b, err, "parse %s", raw)
	return u
}

// benchWebsite: a static website served by a distribution on its own
// domain (simulated with the Host header): the index page with the SPA
// fallback rules evaluated, and an asset under concurrency.
func benchWebsite(b *testing.B, d *deployment) {
	const bkt = "site"
	d.mkBucket(b, bkt)
	for key, body := range map[string][]byte{
		"prod/index.html":    []byte("<!doctype html><h1>home</h1>"),
		"prod/assets/app.js": payload(48 * kib),
	} {
		check(b, d.put(d.root, bkt, key, body), "put %s", key)
	}
	_, err := d.srv.Nodes[0].App.Distributions().Create(d.ctx, distribution.Distribution{
		ID: "perf-site", Enabled: true, Aliases: []string{"www.perf.test"},
		Origin: distribution.Origin{Bucket: bkt, PathPrefix: "/prod"}, Mode: distribution.ModeWebsite,
		DefaultBehavior: distribution.Behavior{Access: distribution.AccessPublic, IndexDocument: "index.html", SPAFallback: "/index.html",
			Cache: &distribution.Cache{CacheControl: "public, max-age=300"}},
		Behaviors: []distribution.Behavior{
			{PathPattern: &distribution.PathPattern{Type: distribution.PatternGlob, Pattern: "/assets/**"},
				Cache: &distribution.Cache{CacheControl: "public, max-age=31536000, immutable"}},
		},
	})
	check(b, err, "create distribution")
	// Every node loads the distribution.
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := d.getURL(d.http, d.srv.S3URL+"/", "www.perf.test", false)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			b.Fatalf("the distribution does not answer: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	b.Run("index", func(b *testing.B) {
		serial(b, func(int) error { _, err := d.getURL(d.http, d.srv.S3URL+"/", "www.perf.test", false); return err })
	})
	b.Run("spa-route", func(b *testing.B) {
		serial(b, func(int) error {
			_, err := d.getURL(d.http, d.srv.S3URL+"/app/settings", "www.perf.test", false)
			return err
		})
	})
	b.Run("asset-48KiB-parallel", func(b *testing.B) {
		b.SetBytes(48 * kib)
		parallel(b, func(int) error {
			_, err := d.getURL(d.http, d.srv.S3URL+"/assets/app.js", "www.perf.test", false)
			return err
		})
	})
}
