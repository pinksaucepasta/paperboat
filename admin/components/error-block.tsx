"use client"

import { LoadError } from "@/components/load-error"
import { ApiError } from "@/lib/api"
import { integrationState } from "@/lib/integrations"

/**
 * LoadError for the panel's reads. A refusal (403) or a service this server has not configured (`*_not_configured`) will
 * not change on retry. A provider that is down (Stripe, PostHog, GlitchTip) is named: it is theirs to fix, not a failure
 * of this panel.
 */
export function ErrorBlock({ what, error, retry }: { what: string; error: Error; retry: () => unknown }) {
  const api = error instanceof ApiError ? error : undefined
  const state = integrationState(api?.code ?? "")
  return (
    <div role="alert" data-error-block>
      <LoadError
        what={what}
        error={error}
        retry={retry}
        final={api?.status === 403 || state.kind === "not_configured"}
        sentence={
          state.kind === "down"
            ? `${state.provider} isn’t answering.`
            : state.kind === "rate_limited"
              ? `${state.provider} is rate limiting; try again in a minute.`
              : undefined
        }
      />
    </div>
  )
}
