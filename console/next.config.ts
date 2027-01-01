import { execSync } from "node:child_process"
import { createHash } from "node:crypto"
import { readdirSync, readFileSync } from "node:fs"
import { join } from "node:path"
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

/** What a worker and the WebAssembly beside it are asked for with: their contents, so browsers may keep them until a build changes them. */
const versionOf = (assets: string) => {
  const folder = join(import.meta.dirname, "public", assets)
  const hash = createHash("sha256")
  for (const name of readdirSync(folder).sort()) hash.update(name).update(readFileSync(join(folder, name)))
  return hash.digest("hex").slice(0, 16)
}
const workers = { terminal: versionOf("terminal"), "environment-vault": versionOf("environment-vault") }
const forGood = [{ key: "Cache-Control", value: "public, max-age=31536000, immutable" }]

// The admin panel's policy (admin/next.config.ts) with what the console needs besides.
const csp = [
  "default-src 'self'",
  // Next injects inline bootstrap scripts and styles; the terminal and the ENV vault run WebAssembly.
  "script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval'" +
    (process.env.NODE_ENV === "production" ? "" : " 'unsafe-eval'"),
  "style-src 'self' 'unsafe-inline'",
  // Pictures from other hosts (a GitHub avatar); connect-src reaches any https host already.
  "img-src 'self' data: blob: https:",
  // A bundler may start a worker from a blob.
  "worker-src 'self' blob:",
  "font-src 'self' data:",
  // Terminals and the inspector connect to relays, a team's own among them, and recordings come from the team's own
  // bucket: hosts no build knows. The error tracker and analytics are https too.
  "connect-src 'self' https: wss:",
  "object-src 'none'",
  "frame-src 'none'",
  "frame-ancestors 'none'",
  "base-uri 'none'",
  // Signing out goes on to the sign-in provider, and signing in to a tunnel posts to that tunnel's own host.
  "form-action 'self' https:",
].join("; ")

const nextConfig: NextConfig = {
  env: {
    NEXT_PUBLIC_SENTRY_RELEASE: release ?? "",
    NEXT_PUBLIC_TERMINAL_VERSION: workers.terminal,
    NEXT_PUBLIC_VAULT_VERSION: workers["environment-vault"],
  },
  // A host with two slots builds into the one the live server is not running from.
  distDir: process.env.NEXT_DIST_DIR || ".next",
  // Only for a build whose browser maps tools/release/console-sourcemaps.sh uploads and deletes.
  ...(process.env.PB_CONSOLE_SOURCE_MAPS === "1" && { productionBrowserSourceMaps: true }),
  turbopack: {
    // The workspace: packages/ui and the root node_modules are outside this folder.
    root: join(import.meta.dirname, ".."),
    resolveAlias: Object.fromEntries(
      ["shiki/langs", "shiki/wasm", "@pierre/theming/themes", "@pierre/highlights/themes/loader"].map((name) => [
        name,
        "./lib/no-shiki-catalogue.js",
      ]),
    ),
    // Icon files without the three weights the console never draws.
    rules: { "**/@phosphor-icons/react/dist/defs/*.es.js": { loaders: ["./tools/phosphor-weights-loader.cjs"] } },
  },
  // No page optimises images, and the images are built without sharp (console/Dockerfile).
  images: { unoptimized: true },
  cacheComponents: true,
  partialPrefetching: true,
  allowedDevOrigins: publicHost ? [publicHost] : [],
  // The Funnel serves the dev server for review; the badge covers real UI. Errors still overlay.
  devIndicators: false,
  // The tunnel edge sends signed-out browsers to <console>/.paperboat/access/login.
  async rewrites() {
    return [{ source: "/.paperboat/access/login", destination: "/access-login" }]
  },
  // Domains live on the Network page, Recordings on the Terminals page and Activity in Logs; old links still land there.
  async redirects() {
    return [
      { source: "/domains", destination: "/network/domains#domains", permanent: false },
      { source: "/recordings", destination: "/terminals?view=recordings", permanent: false },
      { source: "/machines", destination: "/", permanent: false }, // the machine list; the menu bar app and the server link here
      { source: "/access/tokens", destination: "/access?tab=tokens", permanent: false }, // the parent of /access/tokens/new
      { source: "/activity", destination: "/logs", permanent: false },
      { source: "/machines/:machineId/activity", destination: "/machines/:machineId/logs", permanent: false },
    ]
  },
  async headers() {
    return [
      {
        source: "/:path*",
        headers: [
          { key: "Content-Security-Policy", value: csp },
          { key: "X-Content-Type-Options", value: "nosniff" },
          // Never the path or query; the origin stays, because the edge's sign-in callback checks it.
          { key: "Referrer-Policy", value: "strict-origin" },
          { key: "X-Frame-Options", value: "DENY" },
          ...(release ? [{ key: "X-Paperboat-Build", value: release }] : []),
        ],
      },
      // A shared recording's address holds its key behind the "#": nothing of the address goes to anyone.
      { source: "/r/:path*", headers: [{ key: "Referrer-Policy", value: "no-referrer" }] },
      // The Ghostty core's URL carries its version, so browsers may keep it for good.
      { source: "/terminal/ghostty-vt-0.6.1.wasm", headers: forGood },
      // Only this build's version: a page from before a deploy must not keep the new files under the old one.
      // A development server hashes once and its files may change after.
      ...(process.env.NODE_ENV === "production"
        ? Object.entries(workers).map(([folder, version]) => ({
            source: `/${folder}/:file`,
            has: [{ type: "query" as const, key: "v", value: version }],
            headers: forGood,
          }))
        : []),
    ]
  },
  experimental: {
    // The shared parts are many small files, and the default merging put the same ones into several chunks (up to 54 kB
    // more a page). With these the browser fetches only the parts of a merged chunk it does not have yet.
    // Experimental in Next: remove this line if chunks fail to load.
    turbopackChunking: { generateComponentChunks: true, minComponentChunkSize: 5000, minChunkSize: 25000 },
    // Set by `next upgrade --agent=security` (16.4.0 → 16.4.2, security advisory).
    agentUpgrade: "security",
    // The persisted dev cache served stale CSS and kept re-emitting the client entry,
    // which made every open tab reload in a loop. Dev starts are fast enough without it.
    turbopackFileSystemCacheForDev: false,
    // The server and edge bundles' maps, uploaded to GlitchTip and deleted by tools/release/console-sourcemaps.sh (same switch as the browser maps).
    ...(process.env.PB_CONSOLE_SOURCE_MAPS === "1" && { serverSourceMaps: true }),
  },
}

// Browser source maps are uploaded to GlitchTip by tools/release/console-sourcemaps.sh, never by the build.
export default withSentryConfig(nextConfig, {
  release: { name: release },
  sourcemaps: { disable: true },
  telemetry: false,
  silent: true,
})
