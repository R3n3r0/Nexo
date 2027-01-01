# Nexo launch playbook

This is a maintainer checklist and copy kit, not an announcement already published. Confirm each claim against the release you are promoting. The first release was in October 2026; Nexo is still young.

## Positioning

**Own your storage. Serve your media.**

Nexo is a self-hosted, open-source S3-compatible object store in Go, with a web console and built-in HLS streaming. An optional worker generates adaptive video renditions and responsive images. Run it on a single disk or scale to a cluster.

Suggested GitHub About description (under 350 characters):

> Open-source, self-hosted S3-compatible object storage in Go. A MinIO alternative with a built-in web console, HLS streaming, responsive images, custom domains, erasure coding and clustering. AGPL-3.0.

Set the repository Website field to https://r3n3r0.github.io/Nexo/.

## Before launch

- [ ] Verify the latest release, checksums, Docker image and installation from a clean machine; run the local [quickstart](../user/quickstart.md).
- [ ] Verify a put/get checksum round trip and a backup/restore with disposable data.
- [ ] Verify a MinIO migration on separate storage, including a versioned object and policies; follow the [migration guide](../user/migrate-from-minio.md).
- [ ] Check the actual release's CI and [compatibility matrix](../user/reference/s3-compatibility.md), including known differences.
- [ ] Run the documented benchmarks ([methodology](../bench/README.md)). Comparative numbers are not available until measured under the same workload, hardware, persistence and durability settings for every store. Record versions, configurations and raw results.
- [ ] Check GitHub's About description, website and social preview. The existing [1280 × 640 social asset](../user/images/social-preview.png) can be uploaded under Settings → General → Social preview; verify that GitHub uses it when sharing.
- [ ] Prepare a short real screen recording; see below.
- [ ] Make sure maintainers can answer bug reports and comments for at least 48 hours after launching.
- [ ] Decide whether to enable GitHub Discussions; start with Issues if capacity is limited.

### Public demo: deployment requirements

The existing screenshot and GIF deployment is intentionally bound to loopback. Do not expose it directly on the Internet or share root credentials. A live demo needs separate infrastructure, synthetic files only, no production secrets, network isolation and restricted outbound access. Prefer a read-only visitor role; if writes are enabled, isolate every session, cap storage/request rates, automatically expire data and prevent public arbitrary file hosting. Test teardown and resource limits before publication. Until a host and budget are approved, use the GIF and the local working quickstart rather than a public admin instance.

### Existing demo and social video

Run from the root (requires the normal build/Playwright prerequisites and ffmpeg with libx264 for optional MP4 export):

```bash
DEMO_MP4="$PWD/bin/nexo-demo.mp4" make demo-gif
```

This exports a real recording of the console's existing flow, along with the README GIF. It is not a recording of HLS playback. For a second ~30-second media-focused video, capture a real demo instance:

| Time | Show | On-screen caption |
|---|---|---|
| 0–5s | Start the local Docker instance | S3 storage on your own infrastructure |
| 5–12s | Open the console and upload a supported MP4 | Upload once |
| 12–20s | Create a stream link and play the video | Stream as HLS |
| 20–26s | Show the worker's completed video renditions or responsive image variants | Adaptive media (optional worker) |
| 26–30s | Show the logo and repository URL | Try Nexo on GitHub |

Use only your own/demo assets, avoid exposing credentials or real user data, and label any time compression. Do not claim that transcoding is instant.

## Launch channels

Publish one announcement at a time and adapt it to each community. Check current rules and disclose AI assistance where required; the maintainer should describe its actual role. No automated cross-posts, votes, fake testimonials or unsolicited bulk messages.

### Reddit: r/selfhosted (draft)

**Title:** Nexo — self-hosted S3 storage in Go, with a web console and HLS streaming

I've been working on Nexo, an open-source S3-compatible object store for running on your own hardware. It has a web console, a single-binary server, support for erasure-coded drives and clusters, and video streaming and responsive images.

There is a Docker quickstart, a guide for moving from MinIO to fresh storage, and a documented list of supported S3 APIs and their differences. Nexo is still young: start with non-critical data and test your own workload.

I'm looking for practical feedback from people operating home labs or small deployments. What client, workflow or failure scenario would you want covered before considering it?

- Source and local quickstart: https://github.com/R3n3r0/Nexo
- Docs: https://r3n3r0.github.io/Nexo/
- Demo: attach the existing GIF or real MP4
- License: AGPL-3.0

Review the subreddit rules, verify release readiness and add your personal motivation/AI disclosure before posting.

### Show HN

Suggested title: **Show HN: Nexo – Self-hosted S3 storage with built-in HLS streaming**

Submit the repository, not a registration page. Write your own first-person introduction explaining why you built Nexo, the real architecture tradeoffs, what users can try today, current limitations and what feedback you need. See https://news.ycombinator.com/showhn.html. Stay available for technical questions; do not solicit upvotes or use AI-generated comments.

### LinkedIn / Mastodon (draft)

Nexo is an open-source S3-compatible object store for infrastructure you control, written in Go.

It combines an embedded web console, single-drive and cluster deployment modes, and built-in HLS video streaming. An optional worker adds responsive images and video renditions.

If you're evaluating MinIO alternatives, I'd welcome feedback on the compatibility matrix and migration guide.

Try it locally: https://github.com/R3n3r0/Nexo

### Creator outreach (individual, relevant only)

Subject: Nexo — an S3-compatible self-hosted project to try

Hi [name], I enjoyed your coverage of [specific relevant video/article]. I'm the maintainer of Nexo, an open-source S3-compatible store with a web console and video streaming. If you're evaluating storage for [relevant use case], here's the local Docker quickstart and migration guide: https://github.com/R3n3r0/Nexo. No obligation to feature it; practical feedback is welcome. Thanks!

Personalize the bracketed details and send only to creators who cover this topic and accept pitches.

### Search discovery and technical posts

Publish useful, tested articles rather than repeated sales pitches.

1. Moving from MinIO to Nexo without modifying the old drives — show the actual migration and verification.
2. A local S3 endpoint for a home lab — demonstrate put, get, versioning, a share link and cleanup.
3. Serving HLS video and responsive images using Nexo — document the optional worker and the supported input format.
4. Testing Nexo against other stores — share reproducible results with exact test configurations and limitations.

### Community feedback and listings

- Review [issue #53](https://github.com/R3n3r0/Nexo/issues/53) for real-world migration requirements. Check each thread for current relevance; respond only if help is genuinely useful and clearly disclose that you maintain Nexo. Do not bulk-post to unrelated repositories.
- When the first release is over four months old and all requirements are met, make a **human-authored** submission to [Awesome Selfhosted](https://github.com/awesome-selfhosted/awesome-selfhosted-data/blob/master/.github/PULL_REQUEST_TEMPLATE.md). Recheck the rules and existing entries then.
- Invite an independent home-lab user to try recovery and migration. Seek permission before publishing their feedback.

## Thirty days

| Days | Action | Measure |
|---|---|---|
| 1–3 | Verify release and local demo, improve GitHub metadata | Successful clean installation and recovery |
| 4–5 | Publish a technical tutorial and prepare real clips | Tested tutorial and demo |
| 6–9 | Reddit launch and respond to feedback | Useful feedback, issue reports, repo traffic |
| 10–14 | Show HN if ready; follow up on real questions | Referrers, visitors, issues |
| 15–21 | Share one additional use-case article; personal creator outreach | Trial reports and contributions |
| 22–30 | Address blockers; publish real changelog and findings | Releases, repeat users, unresolved blockers |

Record weekly: unique repository visitors, clones, stars, Docker pulls, issues with reproducible feedback, contributors and successful user-reported trials. Use the same time window each week. Stars and pulls are interest signals, not proof of installations or active users. Start with the actual baseline; do not promise growth targets.
