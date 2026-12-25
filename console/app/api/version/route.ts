// The build's source commit and nothing else (next.config.ts bakes it at build time), for the release's fleet check.
export function GET() {
  return Response.json(
    { commit: process.env.NEXT_PUBLIC_SENTRY_RELEASE ?? "" },
    { headers: { "cache-control": "no-store" } },
  )
}
