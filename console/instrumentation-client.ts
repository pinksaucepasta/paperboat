import * as Sentry from "@sentry/nextjs"
import { whenConfigured } from "@/lib/runtime-config"
import { sentryOptions } from "@/lib/sentry-options"

whenConfigured(() => Sentry.init(sentryOptions()))
