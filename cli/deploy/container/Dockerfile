# Built from the repository root: docker build -f cli/deploy/container/Dockerfile .
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
# The workspace here holds only the two modules pb is built from.
RUN printf 'go 1.27.5\n\nuse (\n\t./cli\n\t./shared\n)\n' > go.work
COPY shared shared
COPY cli cli
COPY tools/release/check-image-args.sh tools/release/
WORKDIR /src/cli
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
  sh ../tools/release/check-image-args.sh \
  && go run github.com/pinksaucepasta/paperboat/shared/notices/gen -goos "${TARGETOS}" -goarch "${TARGETARCH}" -extra 'upstream/licenses/*' -o ../shared/notices/notices.txt.gz ./cmd/pb \
  && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -tags notices \
    -ldflags "-s -w -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.Version=${PAPERBOAT_VERSION} -X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.ProtocolVersion=1" \
    -o /out/pb ./cmd/pb

FROM debian:bookworm-slim@sha256:7b140f374b289a7c2befc338f42ebe6441b7ea838a042bbd5acbfca6ec875818 AS runtime
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
# A build without the full commit is refused.
RUN printf '%s\n' "${PAPERBOAT_COMMIT}" | grep -Eq '^[0-9a-f]{40}$'
LABEL org.opencontainers.image.version="${PAPERBOAT_VERSION}" \
      org.opencontainers.image.revision="${PAPERBOAT_COMMIT}"
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates git openssh-server tini \
  && rm -rf /var/lib/apt/lists/* \
  && groupadd --gid 10001 paperboat \
  && useradd --uid 10001 --gid 10001 --home-dir /workspace --no-create-home --shell /bin/bash paperboat \
  && install -d -o 10001 -g 10001 -m 0700 /workspace /state

COPY --from=build /out/pb /usr/local/bin/pb

# One supervisor in Go (pb daemon --foreground): it checks the state tree, enrolls on the first start from
# PAPERBOAT_ENROLLMENT_CREDENTIAL, starts the session owner and runs hostd as the user it runs as. This image
# runs as the unprivileged paperboat user, its state on the /var/lib/paperboat volume. tini only reaps orphaned processes.
# PAPERBOAT_USER_MODE: every process in the image (docker exec pb login too) uses the same user-mode state layout.
# Not /var/lib/paperboat: that is a root install's, and pb refuses one that root does not own.
ENV HOME=/workspace XDG_STATE_HOME=/state PAPERBOAT_USER_MODE=1
USER 10001:10001
WORKDIR /workspace
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/pb", "daemon", "--foreground"]
