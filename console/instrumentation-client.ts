import * as Sentry from "@sentry/nextjs"
import { whenConfigured } from "@/lib/runtime-config"
import { sentryOptions } from "@/lib/sentry-options"

/** Error reporting in the browser. */
whenConfigured(() => Sentry.init(sentryOptions()))
