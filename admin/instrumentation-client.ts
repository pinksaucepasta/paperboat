import * as Sentry from "@sentry/nextjs"
import { whenConfigured } from "@/lib/runtime-config"
import { adminSentryOptions } from "@/lib/sentry"

/** Error reporting in the browser. */
whenConfigured(() => Sentry.init(adminSentryOptions()))
