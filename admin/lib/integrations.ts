/**
 * Optional integrations: each answers "not configured" (nothing to fix, say so in one line) and "down" (a short error
 * with the support reference) with different codes. The server's codes, by provider.
 */
const down: Record<string, string> = {
  analytics_unavailable: "PostHog",
  money_unavailable: "Stripe",
  operator_evidence_unavailable: "GlitchTip",
}

export type IntegrationState = { kind: "not_configured" } | { kind: "down"; provider: string } | { kind: "rate_limited"; provider: string } | { kind: "other" }

export function integrationState(code: string): IntegrationState {
  if (code.endsWith("_not_configured")) return { kind: "not_configured" }
  if (code === "sentry_rate_limited") return { kind: "rate_limited", provider: "GlitchTip" }
  const provider = down[code]
  return provider ? { kind: "down", provider } : { kind: "other" }
}
