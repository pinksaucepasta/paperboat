import type { NextConfig } from "next"
import { withSentryConfig } from "@sentry/nextjs/config"
import { errorReports, release, securityHeaders, sharedConfig } from "../packages/ui/next.shared"

const nextConfig: NextConfig = {
  ...sharedConfig({
    appDir: import.meta.dirname,
    publicUrl: process.env.ADMIN_ORIGIN,
    sourceMaps: process.env.PB_ADMIN_SOURCE_MAPS === "1",
  }),
  env: { NEXT_PUBLIC_SENTRY_RELEASE: release ?? "" },
  poweredByHeader: false,
  async headers() {
    return [
      {
        source: "/:path*",
        // The policy is set per request in proxy.ts.
        headers: [
          ...securityHeaders("no-referrer"),
          // Operator data is never cached by the browser or a proxy.
          { key: "Cache-Control", value: "no-store" },
        ],
      },
      // The public settings hold no operator data and are revalidated by their ETag.
      { source: "/runtime-config.js", headers: [{ key: "Cache-Control", value: "private, no-cache" }] },
    ]
  },
}

export default withSentryConfig(nextConfig, errorReports)
