// What the two apps' next.config.ts share. The images carry this file too: Next reads the config again at start.
import { execSync } from "node:child_process"
import { join } from "node:path"
import type { NextConfig } from "next"

/** Error reports name the build by its commit (SENTRY_RELEASE overrides it); a build outside a checkout has none. */
export const release =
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

type Options = {
  /** The app's folder. */
  appDir: string
  /** The address the app is reached at, also in development, where the dev server has to accept it. */
  publicUrl: string | undefined
  /** Only for a build whose maps tools/release/web-sourcemaps.sh uploads and deletes. */
  sourceMaps: boolean
}

export function sharedConfig({ appDir, publicUrl, sourceMaps }: Options) {
  return {
    // A host with two slots builds into the one the live server is not running from.
    distDir: process.env.NEXT_DIST_DIR || ".next",
    // The workspace: packages/ui and the root node_modules are outside the app's folder.
    turbopack: { root: join(appDir, "..") },
    poweredByHeader: false,
    // No page optimises images, and the images are built without sharp (deploy/Dockerfile).
    images: { unoptimized: true },
    allowedDevOrigins: publicUrl ? [new URL(publicUrl).hostname] : [],
    // The badge would cover the page under review. Errors still overlay.
    devIndicators: false,
    ...(sourceMaps && { productionBrowserSourceMaps: true }),
    experimental: {
      // The persisted dev cache served stale CSS and kept re-emitting the client entry, which made every open tab
      // reload in a loop. Dev starts are fast enough without it.
      turbopackFileSystemCacheForDev: false,
      ...(sourceMaps && { serverSourceMaps: true }),
    },
  } satisfies NextConfig
}

/** The headers every page of both apps is served with; each adds its own. */
export const securityHeaders = (referrerPolicy: string) => [
  { key: "X-Content-Type-Options", value: "nosniff" },
  { key: "Referrer-Policy", value: referrerPolicy },
  { key: "X-Frame-Options", value: "DENY" },
  ...(release ? [{ key: "X-Paperboat-Build", value: release }] : []),
]

/** For withSentryConfig: maps are uploaded to the error tracker by tools/release/web-sourcemaps.sh, never by the build. */
export const errorReports = {
  release: { name: release },
  sourcemaps: { disable: true },
  telemetry: false,
  silent: true,
}
