import * as Sentry from "@sentry/nextjs"
import { sentryOptions } from "@/lib/sentry-options"

const init = () => Sentry.init(sentryOptions())

// Next's chunks load async and may run before /runtime-config.js in <head> has; the parser has run it by DOMContentLoaded.
if (window.__PB_CONFIG__) init()
else addEventListener("DOMContentLoaded", init, { once: true })
