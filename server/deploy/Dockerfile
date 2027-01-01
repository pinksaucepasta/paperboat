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

WORKDIR /src/server

COPY server/go.mod server/go.sum ./
COPY shared /src/shared
RUN GOWORK=off go mod download

COPY server .
RUN case "${PAPERBOAT_EDITION}" in core) rm -rf ee; main=cmd/paperboat-server ;; ee) main=ee/cmd/paperboat-server ;; *) echo 'PAPERBOAT_EDITION must be core or ee' >&2; exit 1 ;; esac \
  && printf '%s\n' "${PAPERBOAT_VERSION}" | grep -Eq '^[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.(0|[1-9][0-9]*)$' \
  && printf '%s\n' "${PAPERBOAT_COMMIT}" | grep -Eq '^[0-9a-f]{40}$' \
  && case "${PAPERBOAT_SENTRY_DSN}" in "") ;; *[!A-Za-z0-9:/@.-]*) exit 1 ;; https://?*) ;; *) exit 1 ;; esac \
  && { test -z "${PAPERBOAT_SENTRY_DSN}" || printf '%s\n' "${PAPERBOAT_SENTRY_DSN}" | grep -Eq '^https://[A-Za-z0-9]+@[A-Za-z0-9.-]+(:[0-9]+)?/[0-9]+$'; } \
  && { test -z "${PAPERBOAT_DEFAULT_RELEASE_BASE_URL}" || printf '%s\n' "${PAPERBOAT_DEFAULT_RELEASE_BASE_URL}" | grep -Eq '^https://[a-z0-9.-]+$'; } \
  && { test -z "${PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN}" || printf '%s\n' "${PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN}" | grep -Eq '^[a-z0-9-]+(\.[a-z0-9-]+)+$'; } \
  && { test -z "${PAPERBOAT_DEFAULT_SSH_ENDINGS}" || printf '%s\n' "${PAPERBOAT_DEFAULT_SSH_ENDINGS}" | grep -Eq '^[a-z0-9.-]+(,[a-z0-9.-]+)*$'; } \
  && sentry_release= \
  && if test -n "${PAPERBOAT_SENTRY_DSN}"; then sentry_release="paperboat-server:${PAPERBOAT_VERSION}"; fi \
  && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
    -ldflags "-s -w -X github.com/pinksaucepasta/paperboat/server/internal/buildinfo.Version=${PAPERBOAT_VERSION} -X github.com/pinksaucepasta/paperboat/server/internal/buildinfo.Commit=${PAPERBOAT_COMMIT} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultSentryDSN=${PAPERBOAT_SENTRY_DSN} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultSentryRelease=${sentry_release} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultReleaseBaseURL=${PAPERBOAT_DEFAULT_RELEASE_BASE_URL} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultLocalAccessBaseDomain=${PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN} -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultSSHEndings=${PAPERBOAT_DEFAULT_SSH_ENDINGS}" \
    -o /out/paperboat-server "./${main}" \
  && { go version -m /out/paperboat-server | grep -q "/server/${main}\$" || { echo "this binary is not the ${PAPERBOAT_EDITION} server" >&2; exit 1; }; } \
  && deps=$(GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go list -deps "./${main}") \
  && { test "${PAPERBOAT_EDITION}" = ee || ! printf '%s\n' "$deps" | grep -q '/server/ee\(/\|$\)' || { echo 'the core server holds server/ee' >&2; exit 1; }; } \
  && GOWORK=off go run github.com/pinksaucepasta/paperboat/shared/notices/gen -goos "${TARGETOS}" -goarch "${TARGETARCH}" -o /out/licenses.txt "./${main}"

FROM debian:bookworm-slim@sha256:7b140f374b289a7c2befc338f42ebe6441b7ea838a042bbd5acbfca6ec875818 AS runtime

ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
# The deployed commit is checkable on the image itself (OCI image-spec annotation, as cloudflared and
# Teleport images carry it); a build without the full commit is refused.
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

ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["/usr/local/bin/paperboat-server", "serve"]
