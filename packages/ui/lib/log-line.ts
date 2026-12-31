import { logger, type Log } from "@sentry/core"
import { isSupportReference } from "@/lib/error-reference"

/** Every message of the page servers' own log. */
const messages = [
  "console api failure",
  "control plane unreachable",
  "console prefetch failure",
  "console prefetch unreachable",
] as const

/** The fields a line may take to the error tracker and the form each has; any other stays in the journal. */
const fields: Record<string, RegExp> = {
  status: /^[1-5]\d\d$/,
  method: /^[A-Z]{3,7}$/,
  route: /^[a-z:/-]{1,200}$/,
  path: /^[a-z-]{1,64}$/,
}

/** Writes a failure of the page's server to its journal and, where one is set up, to the error tracker. */
export function logFailureLine(msg: (typeof messages)[number], details: Record<string, unknown>) {
  console.error(JSON.stringify({ msg, ...details }))
  logger.error(msg, details)
}

/** What of a line leaves for the error tracker: a message and fields from the lists above, and nothing the SDK added. */
export function maskLog(log: Log): Log | null {
  const message = String(log.message)
  if (!messages.some((known) => known === message)) return null
  const given = log.attributes ?? {}
  const attributes: Record<string, unknown> = {}
  for (const [name, form] of Object.entries(fields)) {
    const value = String(given[name] ?? "")
    if (form.test(value)) attributes[name] = value
  }
  for (const name of ["sentry.release", "sentry.environment"]) if (given[name]) attributes[name] = given[name]
  const reference = given.support_reference
  if (!isSupportReference(reference)) return { level: log.level, message, attributes }
  // The tracker searches the text only.
  return {
    level: log.level,
    message: `${message} ${reference}`,
    attributes: { ...attributes, support_reference: reference },
  }
}
