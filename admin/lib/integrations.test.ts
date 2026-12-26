import { expect, test } from "bun:test"
import { integrationState } from "@/lib/integrations"

// Both states of every optional integration the panel reads: unset is not an error, down is a different one.
const integrations = [
  { name: "Stripe", unset: "money_not_configured", down: "money_unavailable" },
  { name: "PostHog", unset: "analytics_not_configured", down: "analytics_unavailable" },
]

for (const i of integrations) {
  test(`${i.name}: unset and down are told apart`, () => {
    expect(integrationState(i.unset)).toEqual({ kind: "not_configured" })
    expect(integrationState(i.down)).toEqual({ kind: "down", provider: i.name })
  })
}

test("the error tracker is only ever down: a server without one does not offer it", () => {
  expect(integrationState("operator_evidence_unavailable")).toEqual({ kind: "down", provider: "The error tracker" })
})

test("release authority is only ever set or unset", () => {
  expect(integrationState("release_authority_not_configured").kind).toBe("not_configured")
})

test("an ordinary failure is neither", () => {
  expect(integrationState("forbidden")).toEqual({ kind: "other" })
  expect(integrationState("timeout")).toEqual({ kind: "other" })
})
