# Built from the repository root: docker build -f relay/deploy/Dockerfile .
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
ARG PAPERBOAT_SENTRY_DSN

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
ARG PAPERBOAT_SENTRY_DSN
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
# The workspace chooses the dependency versions, so it needs the go.mod of every module in it.
COPY go.work go.work.sum ./
COPY cli/go.mod cli/go.sum cli/
COPY edge/go.mod edge/go.sum edge/
COPY helper/go.mod helper/go.sum helper/
COPY relay/go.mod relay/go.sum relay/
COPY server/go.mod server/go.sum server/
COPY shared shared
COPY relay relay
COPY tools/release/check-image-args.sh tools/release/
WORKDIR /src/relay
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
  sh ../tools/release/check-image-args.sh \
  && sentry_release="paperboat-relay:${PAPERBOAT_VERSION}" \
  && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w -X github.com/pinksaucepasta/paperboat/shared/buildinfo.Version=${PAPERBOAT_VERSION} -X github.com/pinksaucepasta/paperboat/shared/buildinfo.Commit=${PAPERBOAT_COMMIT} -X github.com/pinksaucepasta/paperboat/shared/reporting.DefaultDSN=${PAPERBOAT_SENTRY_DSN} -X github.com/pinksaucepasta/paperboat/shared/reporting.DefaultRelease=${sentry_release}" -o /out/paperboat-relay ./cmd/paperboat-relay \
  && { test -z "${PAPERBOAT_SENTRY_DSN}" || grep -qF "${PAPERBOAT_SENTRY_DSN}" /out/paperboat-relay; } \
  && go run github.com/pinksaucepasta/paperboat/shared/notices/gen -goos "${TARGETOS}" -goarch "${TARGETARCH}" -o /out/licenses.txt ./cmd/paperboat-relay

FROM debian:bookworm-slim@sha256:7b140f374b289a7c2befc338f42ebe6441b7ea838a042bbd5acbfca6ec875818 AS runtime
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
# Checked again here: this stage is also built on its own (helper/deploy/test-one-machine.sh), and it names the commit.
RUN printf '%s\n' "${PAPERBOAT_COMMIT}" | grep -Eq '^[0-9a-f]{40}$'
LABEL org.opencontainers.image.version="${PAPERBOAT_VERSION}" \
      org.opencontainers.image.revision="${PAPERBOAT_COMMIT}"
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates tini \
  && rm -rf /var/lib/apt/lists/* \
  && groupadd --gid 10001 paperboat-relay \
  && useradd --uid 10001 --gid 10001 --home /var/lib/paperboat-relay --create-home paperboat-relay
COPY --from=build /out/paperboat-relay /usr/local/bin/paperboat-relay
COPY --from=build /out/licenses.txt /usr/share/licenses/paperboat/THIRD_PARTY.txt
RUN install -d -o paperboat-relay -g paperboat-relay /var/lib/paperboat-relay/state
USER paperboat-relay
EXPOSE 443/tcp 443/udp
ENTRYPOINT ["/usr/bin/tini", "--", "paperboat-relay"]
