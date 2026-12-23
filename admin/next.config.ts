import { execSync } from "node:child_process"
import { join } from "node:path"
import type { NextConfig } from "next"
import { withSentryConfig } from "@sentry/nextjs/config"

// The panel is reached through its own origin (ADMIN_ORIGIN), also in development.
const publicHost = process.env.ADMIN_ORIGIN ? new URL(process.env.ADMIN_ORIGIN).hostname : undefined

// Error reports name the build by its commit (SENTRY_RELEASE overrides it; tools/admin-prod.sh builds from an archive, which has no checkout).
const release =
  process.env.SENTRY_RELEASE ||
  (() => {
    try {
      return execSync("git rev-parse HEAD", { stdio: ["ignore", "pipe", "ignore"] }).toString().trim()
    } catch {
      return undefined
    }
  })()

// The browser sends its error events to the tracker named by the DSN (the configured address, never a fixed host).
const trackerOrigin = (() => {
  try {
    return process.env.NEXT_PUBLIC_SENTRY_DSN ? new URL(process.env.NEXT_PUBLIC_SENTRY_DSN).origin : undefined
  } catch {
    return undefined
  }
})()

const csp = [
  "default-src 'self'",
  // Next injects inline bootstrap scripts and styles; nothing else may run, load or frame.
  "script-src 'self' 'unsafe-inline'" + (process.env.NODE_ENV === "production" ? "" : " 'unsafe-eval'"),
  "style-src 'self' 'unsafe-inline'",
  "img-src 'self' data:",
  "font-src 'self' data:",
  ["connect-src 'self'", trackerOrigin].filter(Boolean).join(" "),
  "frame-ancestors 'none'",
  "base-uri 'none'",
  "form-action 'self'",
].join("; ")

const nextConfig: NextConfig = {
  env: {
    NEXT_PUBLIC_SENTRY_RELEASE: release ?? "",
    // Few operators, so more of their page loads are traced than of the console's (packages/ui/lib/sentry-options.ts).
    NEXT_PUBLIC_SENTRY_TRACES_SAMPLE_RATE: process.env.NEXT_PUBLIC_SENTRY_TRACES_SAMPLE_RATE ?? "0.1",
  },
  // The workspace: packages/ui and the root node_modules are outside this folder.
  turbopack: { root: join(import.meta.dirname, "..") },
  // Only for tools/admin-prod.sh, which uploads the maps to GlitchTip and deletes them before the host gets them.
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
          { key: "Content-Security-Policy", value: csp },
          { key: "X-Content-Type-Options", value: "nosniff" },
          { key: "Referrer-Policy", value: "no-referrer" },
          { key: "X-Frame-Options", value: "DENY" },
          // Operator data is never cached by the browser or a proxy.
          { key: "Cache-Control", value: "no-store" },
        ],
      },
    ]
  },
  experimental: {
    turbopackFileSystemCacheForDev: false,
    ...(process.env.PB_ADMIN_SOURCE_MAPS === "1" && { serverSourceMaps: true }),
  },
}

// Source maps are uploaded to GlitchTip by tools/console-sourcemaps.sh, never by the build.
export default withSentryConfig(nextConfig, {
  release: { name: release },
  sourcemaps: { disable: true },
  telemetry: false,
  silent: true,
})
