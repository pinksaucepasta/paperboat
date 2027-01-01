import * as Sentry from "@sentry/nextjs"
import { sentryOptions } from "@/lib/sentry-options"

/** Error reporting on the server, which runs on Node only (proxy.ts too). */
export function register() {
  if (process.env.NEXT_RUNTIME === "nodejs") Sentry.init(sentryOptions())
}

/** Errors Next.js catches while rendering on the server or running a route handler. */
export const onRequestError = Sentry.captureRequestError
