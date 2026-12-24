import { sentryOptions } from "@/lib/sentry-options"

/** The shared options, but one page load in ten is traced: operators are few. */
export const adminSentryOptions = () => sentryOptions(0.1)
