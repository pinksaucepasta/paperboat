import type { Schemas } from "@/lib/api"
import { publicConfig } from "@/lib/runtime-config"

export type Scope = "personal" | "team"

/** A plan as a customer knows it: the server's product codes are `<plan>-<month or year>`; none is Free. */
export function planName(code: string): string {
  if (!code) return "Free"
  const [plan, period] = code.split("-")
  return `${plan.charAt(0).toUpperCase()}${plan.slice(1)}${period === "year" ? ", yearly" : ""}`
}

/** What a counted limit is called in the console. The add-ons are switched on or off and have no number. */
export const limitNames: Record<string, string> = {
  machines: "Machines",
  publications: "Tunnels",
  raw_tunnels: "TCP and UDP tunnels",
  browser_terminals: "Browser terminals",
  viewers_per_terminal: "Viewers per shared terminal",
  seats: "Seats",
}

const allowances: Record<string, string> = {
  ...limitNames,
  bandwidth: "Extra traffic",
  throttle_lift: "Full speed",
  sso: "SSO",
  scim: "SCIM",
}
export const allowanceName = (kind: string) => allowances[kind] ?? kind.replaceAll("_", " ")

export const paymentFailed = (state: string) => state === "past_due" || state === "unpaid"

const operations: Record<string, string> = {
  checkout: "A checkout",
  seats: "A change of seats",
  portal: "A billing page",
  customer: "A new Stripe customer",
}
export const paymentName = (o: Schemas["OperatorBillingOperation"]) => operations[o.kind] ?? "A payment"

/** "https://…/customers/<id>" in the Stripe dashboard this deployment uses; nothing when it is not set. */
export const stripeUrl = (customer: string | undefined) => {
  const dashboard = publicConfig().stripeDashboardUrl
  return customer && dashboard ? `${dashboard.replace(/\/$/, "")}/customers/${encodeURIComponent(customer)}` : undefined
}

/** The mails a customer gets, for the preview beside the reason; the server writes the real one (customers.test.ts holds them together). */
export const mails = {
  banned: (subject: string, reason: string, ownAccounts = false) => ({
    subject: `Paperboat: ${subject} was banned`,
    paragraphs: [
      `${ownAccounts ? `Paperboat banned ${subject}.` : `Paperboat banned ${subject} because it broke the Terms of Service or the Acceptable Use Policy.`} Sign-in sessions and tokens ended, machines can no longer connect, and public links stopped. Your data is kept.`,
      `Reason: ${reason.replace(/[.…]$/, "")}${reason === "…" ? "…" : "."} Reference for an appeal: (added when it is sent).`,
    ],
  }),
  blocked: (address: string, reason: string, ownAccounts = false) => ({
    subject: `Paperboat: ${address} was disabled`,
    paragraphs: [
      `${ownAccounts ? "This address was disabled." : "This address was disabled because it broke the acceptable use policy."} Visitors now see a notice instead of your app.`,
      `Reason: ${reason}`,
    ],
  }),
}

/** A text of the server as a sentence of ours: it starts with a capital. */
export const sentence = (text: string) => text.charAt(0).toUpperCase() + text.slice(1)
