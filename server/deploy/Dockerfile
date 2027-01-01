# Built from the repository root: docker build -f server/deploy/Dockerfile .
# core is the public server image, ee the hosted service's private one. No default: a forgotten argument never puts
# server/ee into the public image.
ARG PAPERBOAT_EDITION
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
ARG PAPERBOAT_SENTRY_DSN
ARG PAPERBOAT_DEFAULT_RELEASE_BASE_URL
ARG PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN
ARG PAPERBOAT_DEFAULT_SSH_ENDINGS

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ARG PAPERBOAT_EDITION
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
ARG PAPERBOAT_SENTRY_DSN
ARG PAPERBOAT_DEFAULT_RELEASE_BASE_URL
ARG PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN
ARG PAPERBOAT_DEFAULT_SSH_ENDINGS
ARG TARGETOS
ARG TARGETARCH
# The server builds on its own, without the workspace.
ENV GOWORK=off
WORKDIR /src
COPY shared shared
COPY server server
COPY tools/release/check-image-args.sh tools/release/
WORKDIR /src/server
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
  case "${PAPERBOAT_EDITION}" in core) rm -rf ee; main=cmd/paperboat-server ;; ee) main=ee/cmd/paperboat-server ;; *) echo 'PAPERBOAT_EDITION must be core or ee' >&2; exit 1 ;; esac \
  && sh ../tools/release/check-image-args.sh '[0-9]+' \
  && sentry_release= \
  && if test -n "${PAPERBOAT_SENTRY_DSN}"; then sentry_release="paperboat-server:${PAPERBOAT_VERSION}"; fi \
  && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
    -ldflags "-s -w -X github.com/pinksaucepasta/paperboat/server/internal/buildinfo.Version=${PAPERBOAT_VERSION} -X github.com/pinksaucepasta/paperboat/server/internal/buildinfo.Commit=${PAPERBOAT_COMMIT} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultSentryDSN=${PAPERBOAT_SENTRY_DSN} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultSentryRelease=${sentry_release} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultReleaseBaseURL=${PAPERBOAT_DEFAULT_RELEASE_BASE_URL} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultLocalAccessBaseDomain=${PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultSSHEndings=${PAPERBOAT_DEFAULT_SSH_ENDINGS}" \
    -o /out/paperboat-server "./${main}" \
  && { go version -m /out/paperboat-server | grep -q "/server/${main}\$" || { echo "this binary is not the ${PAPERBOAT_EDITION} server" >&2; exit 1; }; } \
  && deps=$(CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go list -deps "./${main}") \
  && { test "${PAPERBOAT_EDITION}" = ee || ! printf '%s\n' "$deps" | grep -q '/server/ee\(/\|$\)' || { echo 'the core server holds server/ee' >&2; exit 1; }; } \
  && go run github.com/pinksaucepasta/paperboat/shared/notices/gen -goos "${TARGETOS}" -goarch "${TARGETARCH}" -o /out/licenses.txt "./${main}"

FROM debian:bookworm-slim@sha256:7b140f374b289a7c2befc338f42ebe6441b7ea838a042bbd5acbfca6ec875818 AS runtime
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
# Checked again here: this stage is also built on its own (helper/deploy/test-one-machine.sh), and it names the commit.
RUN printf '%s\n' "${PAPERBOAT_COMMIT}" | grep -Eq '^[0-9a-f]{40}$'
LABEL org.opencontainers.image.version="${PAPERBOAT_VERSION}" \
      org.opencontainers.image.revision="${PAPERBOAT_COMMIT}"
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates curl tini \
  && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=build /out/paperboat-server /usr/local/bin/paperboat-server
COPY --from=build /out/licenses.txt /usr/share/licenses/paperboat/THIRD_PARTY.txt
EXPOSE 8080
# tini takes a replacement command: pbh runs migrate and settings in this image.
ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["/usr/local/bin/paperboat-server", "serve"]
