import { execSync } from "node:child_process"
import { join } from "node:path"
import type { NextConfig } from "next"
import { withSentryConfig } from "@sentry/nextjs/config"

// The panel is reached through its own origin (ADMIN_ORIGIN), also in development.
const publicHost = process.env.ADMIN_ORIGIN ? new URL(process.env.ADMIN_ORIGIN).hostname : undefined

// Error reports name the build by its commit (SENTRY_RELEASE overrides it; an archive has no checkout).
const release =
  process.env.SENTRY_RELEASE ||
  (() => {
    try {
      return execSync("git rev-parse HEAD", { stdio: ["ignore", "pipe", "ignore"] })
        .toString()
        .trim()
    } catch {
      return undefined
    }
  })()

const nextConfig: NextConfig = {
  env: { NEXT_PUBLIC_SENTRY_RELEASE: release ?? "" },
  // No page optimises images, and the images are built without sharp (admin/Dockerfile).
  images: { unoptimized: true },
  // The workspace: packages/ui and the root node_modules are outside this folder.
  turbopack: { root: join(import.meta.dirname, "..") },
  // Only for a build whose maps tools/release/console-sourcemaps.sh uploads and deletes.
  ...(process.env.PB_ADMIN_SOURCE_MAPS === "1" && { productionBrowserSourceMaps: true }),
  // tools/admin-live.sh builds into the slot the live server is not running from.
  distDir: process.env.NEXT_DIST_DIR || ".next",
  allowedDevOrigins: publicHost ? [publicHost] : [],
  devIndicators: false,
  poweredByHeader: false,
  async headers() {
    return [
      {
        source: "/:path*",
        headers: [
          { key: "X-Content-Type-Options", value: "nosniff" },
          { key: "Referrer-Policy", value: "no-referrer" },
          { key: "X-Frame-Options", value: "DENY" },
          // Operator data is never cached by the browser or a proxy.
          { key: "Cache-Control", value: "no-store" },
          ...(release ? [{ key: "X-Paperboat-Build", value: release }] : []),
        ],
      },
      // The public settings hold no operator data and are revalidated by their ETag.
      { source: "/runtime-config.js", headers: [{ key: "Cache-Control", value: "private, no-cache" }] },
    ]
  },
  experimental: {
    turbopackFileSystemCacheForDev: false,
    ...(process.env.PB_ADMIN_SOURCE_MAPS === "1" && { serverSourceMaps: true }),
  },
}

// Source maps are uploaded to GlitchTip by tools/release/console-sourcemaps.sh, never by the build.
export default withSentryConfig(nextConfig, {
  release: { name: release },
  sourcemaps: { disable: true },
  telemetry: false,
  silent: true,
})
