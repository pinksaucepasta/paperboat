"use client"

import { LoadError } from "@/components/load-error"
import { ApiError } from "@/lib/api-error"
import { integrationState } from "@/lib/integrations"

/**
 * LoadError for the panel's reads. A service this server has not configured (`*_not_configured`) and a key it refuses will not change on
 * retry. A provider that is down (Stripe, PostHog, the error tracker) is named: it is theirs to fix, not a failure
 * of this panel.
 */
export function ErrorBlock({
  what,
  error,
  retry,
  className,
}: {
  what: string
  error: Error
  retry: () => unknown
  className?: string
}) {
  const state = integrationState(error instanceof ApiError ? error.code : "")
  return (
    <div role="alert" data-error-block>
      <LoadError
        what={what}
        error={error}
        retry={retry}
        className={className}
        final={state.kind === "not_configured" || state.kind === "key_refused" || undefined}
        sentence={state.kind === "down" ? `${state.provider} isn’t answering.` : undefined}
      />
    </div>
  )
}
