import { execSync } from "node:child_process"
import type { NextConfig } from "next"
import { withSentryConfig } from "@sentry/nextjs/config"

// The console is reached through its public origin (WORKOS_REDIRECT_URI), also in development.
const publicHost = process.env.WORKOS_REDIRECT_URI ? new URL(process.env.WORKOS_REDIRECT_URI).hostname : undefined

// Error reports name the build by its commit (SENTRY_RELEASE overrides it); a build outside a checkout has none.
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
  // tools/console-prod.sh builds into the slot the live server is not running from.
  distDir: process.env.NEXT_DIST_DIR || ".next",
  // Only for tools/console-prod.sh, which uploads the browser maps to GlitchTip and deletes them before the host gets them.
  ...(process.env.PB_CONSOLE_SOURCE_MAPS === "1" && { productionBrowserSourceMaps: true }),
  // Icon files without the three weights the console never draws.
  turbopack: {
    resolveAlias: Object.fromEntries(
      ["shiki/langs", "shiki/wasm", "@pierre/theming/themes", "@pierre/highlights/themes/loader"].map((name) => [
        name,
        "./lib/no-shiki-catalogue.js",
      ]),
    ),
    rules: { "**/@phosphor-icons/react/dist/defs/*.es.js": { loaders: ["./scripts/phosphor-weights-loader.cjs"] } },
  },
  cacheComponents: true,
  partialPrefetching: true,
  allowedDevOrigins: publicHost ? [publicHost] : [],
  // The Funnel serves the dev server for review; the badge covers real UI. Errors still overlay.
  devIndicators: false,
  // The preview/tunnel edge sends signed-out browsers to <console>/.paperboat/access/login (F7-03).
  async rewrites() {
    return [{ source: "/.paperboat/access/login", destination: "/access-login" }]
  },
  // Domains live on the Network page, Recordings on the Terminals page and Activity in Logs; old links still land there.
  async redirects() {
    return [
      { source: "/domains", destination: "/network/domains#domains", permanent: false },
      { source: "/recordings", destination: "/terminals?view=recordings", permanent: false },
      { source: "/machines", destination: "/", permanent: false }, // the machine list; the menu bar app and the server link here
      { source: "/activity", destination: "/logs", permanent: false },
      { source: "/machines/:machineId/activity", destination: "/machines/:machineId/logs", permanent: false },
    ]
  },
  async headers() {
    // The Ghostty core's URL carries its version, so browsers may keep it for good.
    return [
      {
        source: "/terminal/ghostty-vt-0.6.1.wasm",
        headers: [{ key: "Cache-Control", value: "public, max-age=31536000, immutable" }],
      },
    ]
  },
  experimental: {
    // Set by `next upgrade --agent=security` (16.4.0 → 16.4.2, security advisory).
    agentUpgrade: "security",
    // The persisted dev cache served stale CSS and kept re-emitting the client entry,
    // which made every open tab reload in a loop. Dev starts are fast enough without it.
    turbopackFileSystemCacheForDev: false,
    // The server and edge bundles' maps, uploaded to GlitchTip and deleted by tools/console-sourcemaps.sh (same switch as the browser maps).
    ...(process.env.PB_CONSOLE_SOURCE_MAPS === "1" && { serverSourceMaps: true }),
  },
}

// Browser source maps are uploaded to GlitchTip by tools/console-sourcemaps.sh, never by the build.
export default withSentryConfig(nextConfig, {
  release: { name: release },
  sourcemaps: { disable: true },
  telemetry: false,
  silent: true,
})
