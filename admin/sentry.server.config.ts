import * as Sentry from "@sentry/nextjs"
import { adminSentryOptions } from "@/lib/sentry"

Sentry.init(adminSentryOptions())
