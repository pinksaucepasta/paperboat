import * as Sentry from "@sentry/nextjs"
import { whenConfigured } from "@/lib/runtime-config"
import { adminSentryOptions } from "@/lib/sentry"

whenConfigured(() => Sentry.init(adminSentryOptions()))
