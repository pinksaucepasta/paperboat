import * as Sentry from "@sentry/nextjs"
import { adminSentryOptions } from "@/lib/sentry"

/** Error reporting on the server, which runs on Node only (proxy.ts too). */
export function register() {
  if (process.env.NEXT_RUNTIME === "nodejs") Sentry.init(adminSentryOptions())
}

/** Errors Next.js catches while rendering on the server or running a route handler. */
export const onRequestError = Sentry.captureRequestError
