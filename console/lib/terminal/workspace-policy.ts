import type { AccessPolicy } from "@/lib/terminal/queries"

/** Who the policy lets type, in one short phrase: "devs", "everyone", "admins, bo@example.test and 2 more"; "" for nobody. */
export function typists(canType: AccessPolicy["workspace_policy"]["can_type"]): string {
  if (canType.some((who) => who === "*" || who === "role:member")) return "everyone"
  const names = canType.map((who) => {
    const [kind, name] = [who.slice(0, who.indexOf(":")), who.slice(who.indexOf(":") + 1)]
    return kind === "role" ? ({ owner: "the owner", admin: "admins", auditor: "auditors" }[name] ?? name) : name
  })
  if (names.length < 2) return names.join("")
  return names.length === 2 ? names.join(" and ") : `${names.slice(0, 2).join(", ")} and ${names.length - 2} more`
}

/** What the policy leaves an address of the share: "viewer" (only watch), "none", or "" (the owner decides). */
export const limitOf = (policy: AccessPolicy["workspace_policy"], email: string) =>
  policy.people[email] ?? policy.everyone

/** Beside a domain or an address outside the team, while the policy has rules about some people; "" for the others. */
export const undecidedText = (policy: AccessPolicy["workspace_policy"], entry: string, policyName: string) =>
  policy.undecided.includes(entry) ? `${policyName} decides when they join` : ""
