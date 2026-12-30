/**
 * Optional integrations: each answers "not configured" (nothing to fix, say so in one line) and "down" (a short error
 * with the support reference) with different codes. The server's codes, by provider.
 */
const down: Record<string, string> = {
  analytics_unavailable: "PostHog",
  money_unavailable: "Stripe",
  operator_evidence_unavailable: "The error tracker",
}

export type IntegrationState =
  | { kind: "not_configured" }
  | { kind: "key_needed" }
  | { kind: "down"; provider: string }
  | { kind: "other" }

export function integrationState(code: string): IntegrationState {
  if (code.endsWith("_not_configured")) return { kind: "not_configured" }
  if (code.endsWith("_key_needed")) return { kind: "key_needed" }
  const provider = down[code]
  return provider ? { kind: "down", provider } : { kind: "other" }
}
