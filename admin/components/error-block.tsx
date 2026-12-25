"use client"

import { LoadError } from "@/components/load-error"
import { ApiError, isFinalRefusal } from "@/lib/api-error"
import { integrationState } from "@/lib/integrations"

/**
 * LoadError for the panel's reads. A refusal (403) or a service this server has not configured (`*_not_configured`) will
 * not change on retry. A provider that is down (Stripe, PostHog, GlitchTip) is named: it is theirs to fix, not a failure
 * of this panel.
 */
export function ErrorBlock({ what, error, retry }: { what: string; error: Error; retry: () => unknown }) {
  const state = integrationState(error instanceof ApiError ? error.code : "")
  return (
    <div role="alert" data-error-block>
      <LoadError
        what={what}
        error={error}
        retry={retry}
        final={isFinalRefusal(error) || state.kind === "not_configured"}
        sentence={state.kind === "down" ? `${state.provider} isn’t answering.` : undefined}
      />
    </div>
  )
}
