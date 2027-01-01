# The operator admin panel, one image for every installation: its settings are read when it runs (.env.example).
# Build from the repository root.
FROM --platform=$BUILDPLATFORM oven/bun:1.4.5@sha256:3aa040e5445efa09d75bb428a64ba50db13e2b3ac9b6b0c7f145615f62b2ee18 AS manifests
WORKDIR /src
# The lock file covers every member of the workspace, so each manifest must be there, and the patched dependency.
COPY package.json bun.lock ./
COPY admin/package.json admin/
COPY brand/package.json brand/
COPY console/package.json console/
COPY marketing/package.json marketing/
COPY packages/ui/package.json packages/ui/
COPY status/package.json status/
COPY console/patches console/patches

# The production dependencies of the platform the image is for (compiled ones differ), installed without emulation.
# Without sharp, Next's image library: no page optimises images, and it carries libvips (LGPL).
FROM manifests AS deps
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.bun/install/cache,sharing=locked \
  case "${TARGETARCH}" in amd64) cpu=x64 ;; arm64) cpu=arm64 ;; *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; esac \
  && bun install --frozen-lockfile --production --filter ./admin --os=linux --cpu="$cpu" \
  && rm -rf node_modules/.bun/sharp@* node_modules/.bun/@img+* node_modules/.bun/node_modules/sharp node_modules/.bun/node_modules/@img

FROM manifests AS build
ARG PAPERBOAT_COMMIT
RUN --mount=type=cache,target=/root/.bun/install/cache,sharing=locked bun install --frozen-lockfile --filter ./admin
COPY packages packages
COPY admin admin
COPY server/docs/openapi.json server/docs/
COPY tools/release/web-sourcemaps.sh tools/release/
WORKDIR /src/admin
# The licence texts of what the pages ship.
RUN bun ../packages/ui/tools/notices.mjs ../packages/ui/licenses/*
# The source maps leave the served folder here. They stay in the image beside it, where pbh takes them for the error tracker.
RUN PB_ADMIN_SOURCE_MAPS=1 SENTRY_RELEASE="${PAPERBOAT_COMMIT}" NEXT_TELEMETRY_DISABLED=1 bun node_modules/next/dist/bin/next build \
  && rm -rf .next/cache && mkdir .next/cache \
  && PB_SOURCEMAP_KEEP=/sourcemaps sh ../tools/release/web-sourcemaps.sh . .next "${PAPERBOAT_COMMIT}" \
  && find .next -name '*.map' -delete \
  && find /sourcemaps -type f ! -name '*.js' ! -name '*.js.map' -delete

FROM oven/bun:1.4.5-slim@sha256:b780593f3e10918cbdaec3d5a08d52224b9198069a65eb47812085c2ec007643 AS runtime
ARG PAPERBOAT_VERSION
ARG PAPERBOAT_COMMIT
RUN printf '%s\n' "${PAPERBOAT_COMMIT}" | grep -Eq '^[0-9a-f]{40}$'
LABEL org.opencontainers.image.version="${PAPERBOAT_VERSION}" \
      org.opencontainers.image.revision="${PAPERBOAT_COMMIT}"
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 HOSTNAME=0.0.0.0 PORT=3200
WORKDIR /app
# The workspace's layout: admin/node_modules links into the root's.
COPY --from=deps /src ./
COPY --from=build /src/admin/next.config.ts admin/
COPY --from=build /src/packages/ui/next.shared.ts packages/ui/
# Written by the notices step; the repository has no admin/public.
COPY --from=build /src/admin/public admin/public
COPY --from=build --chown=bun:bun /src/admin/.next admin/.next
COPY --from=build /sourcemaps sourcemaps
WORKDIR /app/admin
USER bun
EXPOSE 3200
# exec: Next replaces the shell and gets the stop signal itself.
CMD ["sh", "-c", "exec bun node_modules/next/dist/bin/next start -H \"$HOSTNAME\""]
