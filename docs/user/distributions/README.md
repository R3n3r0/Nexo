# Distributions and cache

A **distribution** exposes a bucket (or one of its prefixes) on one or more of your domains, CloudFront
style: a static site on `www.example.com`, downloads on `download.example.it`, an S3 endpoint dedicated to a
customer on `s3.customer.it`. Every domain can have its own TLS certificate and its own cache
settings; changes reach every node without restarts.

They are managed from the console (**Distributions**, with a creation wizard), with `nexoctl dist` and
`nexoctl cache`, or from the Admin API (`/api/v1/distributions`, `/api/v1/cache`). For a complete end-to-end
example follow the [two-domain static site tutorial](tutorial-static-site.md).

## Modes

| `--mode` | What it serves | Use |
|----------|----------------|-----|
| `website` (default) | GET/HEAD/OPTIONS with HTML responses: index document, SPA, error pages, redirects, headers, per-path behaviors, signed URLs | Static sites, assets, downloads |
| `s3` | The full S3 API of the bucket on the domain (SigV4 signature verified against the public host) | S3 endpoints dedicated to a customer or an application |

In `s3` mode IAM, bucket policies and the bucket's access rules apply; of the distribution only the
domains, the certificate, the restrictions and the default access (`public`, `authenticated` or `deny`)
matter. The website options (per-path behaviors, error pages, redirects, headers) are rejected when saved.

```bash
nexoctl dist create local website --bucket web --prefix /prod --mode website \
  --domain www.example.com --domain example.com --index index.html --spa /index.html
nexoctl dist create local customer --bucket customer --mode s3 --domain s3.customer.it --access authenticated
nexoctl dist list local
nexoctl dist info local website
nexoctl dist disable local website            # the domains answer 403
```

## Domains and routing

A domain is **exact** (`www.example.com`) or **wildcard** (`*.preview.example.com`) and belongs to a single
distribution. For every request Nexo looks at the `Host` header and picks, in order:

1. an exact domain of a distribution;
2. the most specific wildcard domain;
3. `<bucket>.<NEXO_DOMAIN>` (virtual-host style buckets);
4. the main S3 and console domains (`NEXO_SERVER_URL`, `NEXO_BROWSER_REDIRECT_URL`);
5. otherwise the path-style S3 API, or `421 Misdirected Request` with `--unknown-host misdirected`
   (`NEXO_UNKNOWN_HOST`); the dedicated web listeners always answer `421`.

The names the deployment answers on cannot be used as aliases: the main domains, `NEXO_DOMAIN` and the
virtual hosts of other buckets, the hosts of the node endpoints, `localhost` and the machine name (`409`). A
domain under the wildcard of another distribution (`app.example.com` under `*.example.com`) also requires
permissions on that distribution's bucket (`403` otherwise).

```console
$ nexoctl dist domain add local website '*.preview.example.com'
$ nexoctl dist resolve local www.example.it
www.example.it: distribution `website` (alias www.example.it, website), bucket web
```

Distributions answer on two **dedicated listeners**, when configured: `--web-address` (`NEXO_WEB_ADDRESS`,
HTTP and ACME HTTP-01 challenges) and `--web-tls-address` (`NEXO_WEB_TLS_ADDRESS`, HTTPS with the
distributions' certificates chosen by SNI), useful to expose the sites on ports 80/443 without exposing the
S3 API. On the S3 port (9000) they answer according to `--s3-distributions` (`NEXO_S3_DISTRIBUTIONS`): with
`auto` (default) only if the deployment declares the names of the S3 endpoint with `NEXO_SERVER_URL` or
`NEXO_DOMAIN` (as in the configurations of
[`deploy/proxy`](https://github.com/R3n3r0/Nexo/tree/main/deploy/proxy)), with `on` always, with `off` never.
Without declared names the S3 port answers any name that reaches it (load balancers, DNS aliases, service
names): an alias could coincide with the name the S3 clients use. On the S3 port the `/nexo/` paths (health
probes, metrics, RPC between nodes) always belong to the server, whatever the domain.

If a distribution prevents you from using the deployment, start the nodes with `--no-distributions`
(`NEXO_NO_DISTRIBUTIONS=true`): no domain is routed, the Admin API works and the distribution can be
fixed or removed (`nexoctl dist remove`); then restart without the option.

## Behaviors and access

The **default behavior** applies to every path; additional **behaviors** change the behavior of the
paths that match a pattern (`--prefix`, `--glob`, `--regex`, the first match wins) and
inherit the rest from the default.

| `--access` | Who can read |
|------------|--------------|
| `public` | anyone, except for the `deny` access rules and the block public access of the bucket or the cluster |
| `signed` | only with URLs or cookies signed by the keys of a key group (`--key-group`) |
| `authenticated` | only with S3 credentials (SigV4) or the console session |
| `deny` | nobody (403) |

```bash
nexoctl dist behavior add local website --glob '/assets/**' --cache-control 'public, max-age=31536000, immutable'
nexoctl dist behavior add local website --regex '^/downloads/.*\.zip$' --access signed --key-group releases
nexoctl dist behavior add local website --prefix /internal/ --access deny --position 1
nexoctl dist behavior list local website
nexoctl dist test local website /downloads/v1.zip         # which behavior, access and headers
```

A `public` behavior of a `website` distribution answers `403` as long as the
[block public access](../security/sharing.md#public-access-rules-and-block-public-access) of the
bucket or the cluster is on. The origin bucket can stay private: the distribution reads the objects on
behalf of the visitors.

## Website features

| Feature | Command |
|---------|---------|
| Index document | `--index index.html` on `create`, `edit` or a behavior |
| Single page application | `--spa /index.html`: serves that file (200) in place of missing objects |
| Error pages | `nexoctl dist error-page set local website 404 /404.html` (`--response-status` to change the status) |
| Redirects | `dist redirect add` with `--https-only`, `--host-from example.com --to-host www.example.com` or `--from '^/old/(.*)$' --to '/new/$1'` (`--status 301/302/303/307/308`) |
| Response headers | `dist headers --set 'Name: value'`, `--unset`, `--security` (HSTS, nosniff, frame options, referrer policy) |
| CORS | `dist headers --cors-origin https://app.example.com --cors-method GET` |
| Access log | `logging: {accessLog: true, format: combined}` in the YAML of the distribution (`json` by default: a `distribution access` record in the server log, with `event_time` the start of the request and `time` the time of the record) |

## Images in every format on the same URL

When the bucket has an [image rule](../media-worker.md#images-every-format-and-width), the media worker
stores AVIF, WebP, JPEG and PNG variants of every image at several widths. A behavior with the
**images** option serves them **at the URL of the image itself**: the page keeps one URL per photo and
every browser gets the most compact format it decodes.

```bash
nexoctl dist behavior add local website --prefix /photos/ --negotiate-images
```

(in YAML/JSON: `images: {negotiate: true}` on the behavior, or on the default behavior for the whole site; a
behavior with `images: {negotiate: false}` turns it off for its paths. In the console: **Images in every format**
in the editor of a behavior.) On a `GET` or `HEAD` of an image whose variants derive from its current content:

| Request | Served |
|---------|--------|
| `/photos/beach.jpg` | the image at its own size in the most compact format the `Accept` header names: AVIF, then WebP, else JPEG (PNG rather than a flattened JPEG for an image with transparency); `Vary: Accept` |
| `/photos/beach.jpg?w=640` | the narrowest variant at least 640 pixels wide (the widest when none is), format as above |
| `/photos/beach.jpg?format=webp` | that format (`avif`, `webp`, `jpeg`/`jpg`, `png`), no `Vary`; with `w` too |
| `/photos/beach.jpg?format=original` | the original object, exactly as without the option |

The original is also served, unchanged, for an object that is not an image, an image the worker has not
processed yet (or processed from a previous content, until it processes the new one), and a format the worker did
not produce. A malformed `w` or `format` on an image with variants answers `400`. The response carries the
`Content-Type` of the variant, its `ETag` and `Last-Modified` (conditional requests and ranges are answered on the
variant), the `Cache-Control` of the behavior or else of the image, and `X-Nexo-Image-Variant` (`webp 640`,
`avif full`) to see which variant was served. Index documents, the SPA fallback and the error pages are not
affected.

```bash
curl -sI -H 'Accept: image/avif,image/webp,*/*' https://cdn.example.com/photos/beach.jpg   # image/avif
curl -sI -H 'Accept: image/webp,*/*' https://cdn.example.com/photos/beach.jpg             # image/webp (Safari)
curl -sI -H 'Accept: */*' https://cdn.example.com/photos/beach.jpg                        # image/jpeg
curl -sI 'https://cdn.example.com/photos/beach.jpg?w=320&format=png'                     # the 320 px PNG
curl -so beach.jpg 'https://cdn.example.com/photos/beach.jpg?format=original'            # the uploaded bytes
```

```html
<img src="https://cdn.example.com/photos/beach.jpg?w=640"
     srcset="https://cdn.example.com/photos/beach.jpg?w=320 320w,
             https://cdn.example.com/photos/beach.jpg?w=640 640w,
             https://cdn.example.com/photos/beach.jpg?w=1280 1280w"
     sizes="(max-width: 700px) 100vw, 640px" alt="The beach">
```

- **Cache.** The [cache](#cache) of the distribution reads the variant as the file of the sidecar directory it
  is, so its entries are keyed by format and width, never by the `Accept` header: all the browsers that get the
  WebP at 640 pixels share one entry. The entries use the policy of the path of the image and are dropped with
  it: an invalidation of `/photos/beach.jpg` drops its variants, a new content of the image is served as the
  original at once, and when the worker rewrites the variants (`status.json` last) the CDNs in front receive a
  purge of `/photos/beach.jpg` through the purge webhooks. A CDN in front must honor `Vary: Accept` (or key on a
  normalized `Accept`), or serve the explicit `?format=` URLs.
- **Signed URLs.** The query is part of what a signed URL signs: sign the URL with its `?w=` and `?format=`
  (`nexoctl dist sign-url local website '/photos/beach.jpg?w=640'`), or let the page choose them with a custom
  policy whose resource ends with `*` (`--resource 'https://cdn.example.com/photos/*'`) or with signed cookies.
  The `Accept` header is not signed: it only chooses the format of the same image.
- **S3 API.** `GetObject` on the S3 port never changes: it returns the uploaded bytes. A client that wants a
  variant there adds `x-nexo-image-format` (`auto`, `avif`, `webp`, `jpeg`, `png`, `original`) and/or
  `x-nexo-image-width` to the query (`GET /photos/beach.jpg?x-nexo-image-format=auto&x-nexo-image-width=640`):
  they are signed like the rest of the query (SigV4, presigned URLs) and need `s3:GetObject` on the image. The
  `s3` mode of the distributions works the same way.

## Video streaming on your domain

A behavior with the **video** option serves the [HLS presentation](../media-worker.md) of the MP4 videos **below
their URL**: `https://videos.example.com/talks/intro.mp4/master.m3u8` is the multivariant playlist of the video
`talks/intro.mp4` of the origin, with the renditions of the media worker when it made them (240p–4K), and every
file the playlists name (`media.m3u8`, `init.mp4`, `segment.m4s`, `poster.jpg`, `thumbnails.vtt`, `sprite.jpg`) is
a sibling of it. A self-hosted alternative to a CDN with a media packager: give the URL to hls.js, Safari, VLC or a
smart TV.

```bash
nexoctl dist behavior add local website --prefix /talks/ --stream-video
```

(in YAML/JSON: `video: {hls: true}` on the behavior, or on the default behavior for the whole site. In the console:
**Video streaming (HLS)** in the editor of a behavior.)

```html
<video id="player" controls poster="https://videos.example.com/talks/intro.mp4/poster.jpg"></video>
<script src="https://cdn.jsdelivr.net/npm/hls.js@1"></script>
<script>
  const src = 'https://videos.example.com/talks/intro.mp4/master.m3u8';
  const video = document.getElementById('player');
  if (video.canPlayType('application/vnd.apple.mpegurl')) video.src = src; // Safari
  else { const hls = new Hls(); hls.loadSource(src); hls.attachMedia(video); }
</script>
```

- **Stream without download.** The policy action `nexo:GetMediaStream` allows the playlists and segments of a video
  without allowing the download of the original (`s3:GetObject`): a bucket policy that denies `s3:GetObject` on
  `talks/*` keeps the MP4 files private while the videos still play. The access class `stream` of the
  [access rules](../security/access-rules.md) grants exactly that (`read` includes it). A viewer allowed `s3:GetObject`
  streams too.
- **Caching.** The files whose URI names the revision of the video (`?rev=`: media playlists, init and media
  segments) never change: they are sent with `max-age=86400, immutable` (public on a public behavior), so the
  browsers and a CDN in front keep them. The master playlist, the poster and the thumbnails follow the current
  content of the video and are revalidated (`no-cache`); a new upload is played at once.
- **Signed behaviors.** A signed URL of the master playlist must cover the files below it: sign a custom policy
  whose resource ends with `*` (`nexoctl dist sign-url local videos '/talks/intro.mp4/master.m3u8' --resource
  'https://videos.example.com/talks/intro.mp4/*'`). The playlists carry the parameters of the signature to the
  URIs they name, so the player needs nothing else. Signed cookies work as well.
- **Not a video.** A path whose prefix is not a video the packager streams (another type, a missing key) is served
  as the object of that key, so the option is harmless on a path that also holds other files. SSE-C videos are
  never streamed; SSE-S3 and SSE-KMS ones are.

## Signed URLs and cookies

For `--access signed` behaviors Nexo verifies URLs in the CloudFront format (`?Expires=&Signature=&Key-Pair-Id=`,
or `?Policy=` for a policy with a wildcard resource, IP and start date) and the `CloudFront-*` cookies, with
Ed25519 or RSA keys collected in **key groups**:

```bash
nexoctl dist keygroup create local releases                   # generates the key, saves the private one
nexoctl dist keygroup key add local releases --public-key my.pub.pem   # or upload your own public key
nexoctl dist sign-url local website /downloads/v1.zip --expire 1h --ip 203.0.113.0/24
nexoctl dist sign-url local website /premium/ --expire 12h --cookie --resource 'https://www.example.com/premium/*'
```

The host of the signed URL is compared without the default port of its scheme: a URL signed as
`https://www.example.com:443/…` is valid for `Host: www.example.com`, and the other way round.
The signature is verified before the cache and is not part of the cache key. Several keys in the same key
group allow rotating them without interruptions. Server-side signing is also available with
`POST /api/v1/distributions/{id}/sign` (permission `admin:SignDistributionURL`) and from the console.

## Certificates

| Command | Certificate |
|---------|-------------|
| `nexoctl dist cert set local ID --auto` | obtained and renewed through ACME (Let's Encrypt by default) for all the exact domains |
| `nexoctl dist cert set local ID --auto --dns-provider NAME` | obtained through ACME with the DNS-01 challenge: exact **and wildcard** domains |
| `nexoctl dist cert set local ID --cert crt.pem --key key.pem` | uploaded by you (PEM chain, leaf first) |
| `nexoctl dist cert set local ID --none` | none: TLS terminated by a proxy |

ACME configuration of the server: `NEXO_ACME_EMAIL`, `NEXO_ACME_DIRECTORY` (default Let's Encrypt),
`NEXO_ACME_CHALLENGE` (`http-01` on the web listener, `tls-alpn-01` on the web TLS listener), `NEXO_ACME_CA_CERT`
for a private ACME CA. The certificates are stored encrypted in the deployment, distributed to every node and
presented by SNI; in a cluster the renewal is performed by a single node. `nexoctl dist cert list` shows status
and expiry; the metric `nexo_tls_certificate_expiry_seconds{certificate}` feeds the alerts. `--challenge`
chooses the challenge of one distribution (`http-01`, `tls-alpn-01`, `dns-01`) instead of the one of the server.
The ACME certificate is named `acme-<distribution>`; for a distribution id ending in `-`, `.` or `_`, or
longer than 59 characters, the name is the start of the id followed by a hash of the whole id (a certificate
of an earlier version stored under the shortened name is moved to it, not ordered again).
A disabled distribution keeps its certificate (not served, not renewed; renewed if needed as soon as the
distribution is enabled again); the certificate is deleted only when the distribution is deleted or no longer
uses `--auto`.

### Wildcard domains: the DNS-01 challenge

A wildcard domain (`*.preview.example.com`) can only get an ACME certificate through the **DNS-01** challenge:
Nexo publishes a TXT record `_acme-challenge.<domain>` in your DNS zone, waits until the authoritative
nameservers of the zone serve it, asks the CA to validate it and removes it. A distribution with a wildcard
domain and an automatic certificate must use DNS-01 (otherwise it is refused); an uploaded certificate is
still possible. First declare a **DNS provider** (permission `admin:ManageCertificates`):

```bash
# Cloudflare: an API token with the Zone:DNS:Edit permission on the zone
nexoctl admin dns-provider add local cf --type cloudflare --api-token-file cf-token.txt
# AWS Route 53: an access key, or nothing for the ambient credentials of the nodes (instance role...)
nexoctl admin dns-provider add local aws --type route53 --access-key-id AKIA... --secret-access-key-file aws.key
# RFC 2136 (BIND, Knot, PowerDNS): dynamic updates signed with a TSIG key
nexoctl admin dns-provider add local bind --type rfc2136 --nameserver ns1.example.com \
  --tsig-key nexo-acme --tsig-algorithm hmac-sha256 --tsig-secret-file tsig.key

nexoctl admin dns-provider test local cf example.com   # publishes, checks and removes a test record
nexoctl dist cert set local previews --auto --dns-provider cf
```

The Route 53 identity needs `route53:ListHostedZonesByName`, `route53:ListResourceRecordSets`,
`route53:ChangeResourceRecordSets` and `route53:GetChange`; the zone is found by name unless
`--hosted-zone-id` (`--zone-id` for Cloudflare, `--zone` for RFC 2136) names it. The credentials are stored
encrypted in the deployment, never shown again nor written in the logs: the API and the console only tell
whether they are set, and an edit that leaves them empty keeps them. A provider used by a distribution cannot
be removed. `--propagation-timeout` (default 2 minutes) bounds the wait of the record; with split-horizon DNS
or a private zone, `NEXO_ACME_DNS_NAMESERVERS` (`--acme-dns-nameservers`, comma-separated `host[:port]`)
makes Nexo check these nameservers instead of the authoritative ones. The console manages the providers in
**Distributions → Certificates** and the challenge in the **TLS** tab of a distribution.

## Behind one or more proxies

- `NEXO_TRUSTED_PROXIES`: only from these addresses does Nexo accept `X-Forwarded-For/Proto` (or `Forwarded`,
  with `NEXO_FORWARDED_HEADERS=forwarded`) and the **PROXY protocol** on the listeners listed in
  `NEXO_PROXY_PROTOCOL` (`s3`, `console`, `web`). The real client IP feeds the restrictions, the access rules
  and the signed URLs with `--ip`.
- The `Host` must arrive unchanged; `NEXO_TRUST_FORWARDED_HOST=true` only for proxies that rewrite it.
- **Origin secret**: every proxy adds a secret header; requests that reach the nodes without it
  (bypassing the proxy) get `403`.

  ```bash
  nexoctl dist origin-secret rotate local website              # prints the new secret only once
  nexoctl dist restrict local website --origin-secret-header X-Origin-Secret
  ```

  With several proxies, one secret per proxy as a `${secret:proxy-a}` reference in the YAML, resolved on every
  node from `NEXO_SECRET_PROXY_A`.
- **Restrictions by address**: `nexoctl dist restrict local website --deny-ip 203.0.113.0/24` (or
  `--allow-ip`); the rate limit: see [Rate limit](#rate-limit).

Ready-made configurations for nginx, Caddy, Traefik, HAProxy and Cloudflare:
[`deploy/proxy`](https://github.com/R3n3r0/Nexo/tree/main/deploy/proxy).

## Rate limit

A distribution can limit its requests (`restrictions.rateLimit`, console **Security** tab):
`requestsPerSecond` on average, `burst` at once (default: the rate), counted per client address (`per: ip`,
the default: the client behind the trusted proxies) or for the whole distribution (`per: distribution`).
Beyond it a **website** answers `429 Too Many Requests` and an **s3** distribution `503 SlowDown` (what the
S3 SDKs retry), both with `Retry-After`.

```bash
nexoctl dist restrict local website --rate-limit 50 --burst 100              # per client address
nexoctl dist restrict local api --rate-limit 500 --rate-limit-per distribution
nexoctl dist restrict local website --no-rate-limit
```

The address restrictions and the origin secret are checked first: a client they refuse spends no token. The
limit is per node, like the [rate limits of the APIs](../configuration.md#rate-limits): behind a load
balancer over N nodes a distribution admits up to N times its limit. On the S3 listener the requests of an s3
distribution also meet the `ratelimit.s3_*` limits of the S3 API. The refusals are counted in
`nexo_ratelimit_throttled_total{api="web"|"s3",kind="distribution"}` and in the access log of the
distribution with their status.

## Cache

Nexo keeps the responses of the distributions in an in-memory cache (`NEXO_CACHE_MEMORY`, default 256 MiB)
and, with `NEXO_CACHE_DIR`, on disk (`NEXO_CACHE_SIZE`, preferably an SSD separate from the data drives).
The `X-Cache` header tells how each response was served:

| `X-Cache` | Meaning |
|-----------|---------|
| `HIT` | from the cache, fresh |
| `MISS` | from the origin (and cached if possible) |
| `STALE` | expired copy served while it is refreshed or because the origin does not answer |
| `EXPIRED` | expired copy read again from the origin |
| `REVALIDATED` | expired copy confirmed by the origin (same ETag) |
| `BYPASS` | cache skipped (cache disabled, request with credentials, bypass cookie or header) |

### Levels and policies

Settings are inherited: **cluster** (`nexoctl cache settings`) → **distribution** → **domain**
(`--domain`) → **path** (`--behavior`). Every level can choose a **policy** and change single fields of it.

| Built-in policy | TTL | Use |
|-----------------|-----|-----|
| `standard` | 1h (maximum 7d), honors the objects' `Cache-Control` | default |
| `aggressive` | 1d (minimum 1h, maximum 30d), long stale windows | content that rarely changes |
| `immutable-assets` | 365d, in browsers too | assets with a hash in the name |
| `respect-origin` | only what the objects declare | control left to the publisher |
| `disabled` | no cache | always-fresh content |

```bash
nexoctl dist cache set local website --policy standard
nexoctl dist cache set local website --domain www.example.com --policy aggressive --quota 20GiB
nexoctl dist cache set local website --domain '*.preview.example.com' --disable
nexoctl dist cache set local website --behavior '/assets/**' --ttl-default 365d
nexoctl dist cache set local website --behavior '/api/' --behavior-type prefix --disable
nexoctl cache policy create local long --ttl-default 1d --ttl-max 30d --query allowlist:v --stale-while-revalidate 5m
nexoctl dist cache show local website
```

Other useful fields: `--query` (query parameters in the key), `--key-header`/`--key-cookie`,
`--bypass-cookie`, `--negative-ttl` (404/403), `--stale-if-error`, `--compression`, `--range-caching` (video and
large files in chunks), `--warm-on-write`. Responses to authenticated requests are never shared between
different users.

### Invalidation

- **Automatic** (default): when an object changes (PUT, DELETE, copy, metadata, tags) its entries are
  discarded on every domain and every node.
- **Manual**, by exact path, glob, prefix, regex, tag, domain or everything, with `--soft` to mark entries
  as expired instead of deleting them:

  ```bash
  nexoctl dist invalidate local website '/assets/**' --wait
  nexoctl cache purge local website --tag product-42           # objects with x-amz-meta-cache-tag: product-42
  nexoctl cache purge local website --domain static.example.it --all
  nexoctl cache purge list local website
  ```

- **CDN in front of Nexo**: the purge webhooks (`nexoctl cache webhook add`, types `cloudflare`, `fastly`,
  `akamai`, `nginx`, `varnish`, `generic`) propagate every invalidation, with retries and a persistent queue.
  The destinations must be public addresses, except for the networks in `NEXO_CACHE_WEBHOOK_ALLOW`.

Invalidations and warm-ups require only `admin:InvalidateCache`: a deploy pipeline needs no
other permissions.

### Warm-up, diagnostics, statistics

```bash
nexoctl cache warm local website --prefix /assets/ --bandwidth 20MiB --wait
nexoctl cache inspect local https://www.example.com/assets/app.js    # key, policy and level, status on every node
nexoctl cache stats local                                            # hit ratio, bytes, top URLs per domain
nexoctl cache settings local --node-header                           # adds X-Cache-Node to the responses
```

With `nexoctl cache settings local --debug-secret-file debug.secret`, requests with the header
`X-Nexo-Cache-Debug: <secret>` also get `X-Cache-Key` and `X-Cache-Policy`.

### In a cluster

`NEXO_CACHE_MODE` chooses how the nodes share the cache:

| Mode | Behavior |
|------|----------|
| `local` (default) | every node has its own cache |
| `shared` | every key has an owner node (consistent hashing): a single copy in the cluster, capacity adds up |
| `shared+local` | like `shared` plus a small local cache for the most requested objects |

## Permissions

| Permission | For |
|------------|-----|
| `admin:ManageDistributions` | creating and changing distributions and key groups |
| `admin:ManageCertificates` | uploading and removing certificates |
| `admin:SignDistributionURL` | signing URLs and cookies server side |
| `admin:ManageCache` | cache settings, policies and webhooks |
| `admin:InvalidateCache` | invalidations and warm-ups |

## Metrics

`nexo_distribution_requests_total{distribution,host,status}`, `nexo_distribution_bytes_served_total`,
`nexo_distribution_request_duration_seconds`, `nexo_cache_requests_total{distribution,host,result}`,
`nexo_cache_hit_ratio`, `nexo_cache_bytes_served_total{source}`, `nexo_cache_size_bytes`,
`nexo_cache_invalidations_total`, `nexo_cache_webhook_calls_total`, `nexo_ratelimit_throttled_total{api,kind}`.
See [Monitoring](../operations/monitoring.md).

## GitOps

Distributions, cache settings and policies are exported and imported as YAML:

```bash
nexoctl dist export local > distributions.yaml
nexoctl dist import local distributions.yaml
nexoctl dist cache export local website > website-cache.yaml
nexoctl dist cache import local website-cache.yaml
nexoctl cache policy export local > policies.yaml
nexoctl cache policy import local policies.yaml
```

Secrets (origin secrets, webhook tokens) are written as `${secret:name}` references, resolved on the nodes
from the `NEXO_SECRET_*` variables: the YAML files contain no secrets.
