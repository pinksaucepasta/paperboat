# Service container releases

`paperboat-server` is released only as two Linux amd64/arm64 images from one Dockerfile:
`ghcr.io/pinksaucepasta/paperboat/server` (the core, public) and `.../server-ee` (with `server/ee`,
what the hosted service runs). The `server-ee` package's GHCR visibility must remain private.

Use `tools/release/release-version.sh next` (repository root) to select a `YYYY.MM.DD.X` tag. Daily sequence
numbers start at zero and are contiguous, and the tagged commit must be contained
in `main`. The common service workflow refuses to overwrite a version tag,
publishes that immutable version and moves `latest`, attaches OCI source/revision/
version labels, produces SBOM and provenance attestations, and reports the
multi-architecture manifest digest.

Pin production and rollback configuration to the reported digest:

```text
ghcr.io/pinksaucepasta/paperboat/server@sha256:<manifest-digest>
```

The server reports that same release from its own build
version, so the image tag, source commit, and runtime telemetry share one release identity. Image publication does not
create a deploy record in the error tracker.

Before the first unified release, the public relay repository must first contain
the shared workflow on `main`; then replace this caller's bootstrap `@main`
reference with that real commit SHA. Pulling a private server digest requires a
GHCR principal with package read access. Preserve the prior digest, run migrations
under the existing deployment procedure, check `/healthz` and `/readyz`, and roll
back to the recorded digest if the service does not become ready. Database schema
rollback remains governed by the forward-only migration contract.
