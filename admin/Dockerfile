# The operator admin panel, the same image for every installation: nothing of one installation is fixed at build (its public
# settings are read at run time, lib/runtime-config.ts). Build from the repository root.
# The production dependencies of the platform the image is for (sharp's binaries differ), installed without emulation.
FROM --platform=$BUILDPLATFORM oven/bun:1.4.5@sha256:3aa040e5445efa09d75bb428a64ba50db13e2b3ac9b6b0c7f145615f62b2ee18 AS deps
ARG TARGETARCH
WORKDIR /app
COPY admin/package.json admin/bun.lock admin/bunfig.toml ./
RUN case "${TARGETARCH}" in amd64) cpu=x64 ;; arm64) cpu=arm64 ;; *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; esac \
  && bun install --frozen-lockfile --production --os=linux --cpu="$cpu"

FROM --platform=$BUILDPLATFORM oven/bun:1.4.5@sha256:3aa040e5445efa09d75bb428a64ba50db13e2b3ac9b6b0c7f145615f62b2ee18 AS build
ARG PAPERBOAT_COMMIT
WORKDIR /src/admin
COPY admin/package.json admin/bun.lock admin/bunfig.toml ./
RUN bun install --frozen-lockfile
COPY admin .
COPY server/docs/openapi.json ../server/docs/
RUN printf '%s\n' "${PAPERBOAT_COMMIT}" | grep -Eq '^[0-9a-f]{40}$' \
  && SENTRY_RELEASE="${PAPERBOAT_COMMIT}" NEXT_TELEMETRY_DISABLED=1 bun node_modules/next/dist/bin/next build \
  && rm -rf .next/cache && mkdir .next/cache

FROM oven/bun:1.4.5-slim@sha256:b780593f3e10918cbdaec3d5a08d52224b9198069a65eb47812085c2ec007643 AS runtime
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
RUN printf '%s\n' "${PAPERBOAT_COMMIT}" | grep -Eq '^[0-9a-f]{40}$'
LABEL org.opencontainers.image.version="${PAPERBOAT_VERSION}" \
      org.opencontainers.image.revision="${PAPERBOAT_COMMIT}"
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 HOSTNAME=0.0.0.0 PORT=3200
WORKDIR /app
COPY --from=deps /app/node_modules node_modules
COPY --from=build /src/admin/package.json /src/admin/next.config.ts ./
COPY --from=build /src/admin/public public
COPY --from=build --chown=bun:bun /src/admin/.next .next
USER bun
EXPOSE 3200
# exec: Next replaces the shell and gets the stop signal itself.
CMD ["sh", "-c", "exec bun node_modules/next/dist/bin/next start -H \"$HOSTNAME\""]
