import { parseRate, sentryOptions } from "@/lib/sentry-options"

/** The shared options, but one page load in ten is traced: operators are few. */
export const adminSentryOptions = {
  ...sentryOptions,
  tracesSampleRate: parseRate(process.env.NEXT_PUBLIC_SENTRY_TRACES_SAMPLE_RATE, 0.1) || undefined,
}
