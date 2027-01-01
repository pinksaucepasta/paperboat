import type { Operator } from "@/lib/api"
import { can } from "@/lib/roles"

/** Undefined for an address nobody can read ("%E0"). */
function readable(id: string): string | undefined {
  try {
    return decodeURIComponent(id)
  } catch {
    return undefined
  }
}

/**
 * What the server reads ahead for a page opened by its address, by the key its query has: what decides which parts the page
 * has at all (a ban, a failed payment, a run that stopped), which a first visitor's browser cannot know. The pages ask for
 * the same (useApiQuery), and for whatever is missing here.
 */
export function firstReads(pathAndQuery: string, operator: Operator): { key: string[]; path: string }[] {
  const may = (what: keyof typeof can) =>
    (can[what] as string[]).includes(operator.role) && (what !== "billing" || operator.features.includes("billing"))
  // The maintenance bar stands above every page.
  const bar = may("admin") ? [{ key: ["maintenance"], path: "/v1/admin/maintenance" }] : []
  return [...bar, ...pageReads(pathAndQuery, operator, may)]
}

function pageReads(
  pathAndQuery: string,
  operator: Operator,
  may: (what: keyof typeof can) => boolean,
): { key: string[]; path: string }[] {
  const { pathname, searchParams } = new URL(pathAndQuery, "http://page")
  const [, section, id, more] = pathname.split("/")
  const plain = readable(id ?? "")
  if (plain === undefined) return []
  const tab = searchParams.get("tab")
  const sells = operator.features.includes("billing")
  if ((section === "users" || section === "teams") && id && !more) {
    const [scope, record, key] = section === "users" ? ["personal", "accounts", "account"] : ["team", "teams", "team"]
    const workspace = encodeURIComponent(`${scope}:${plain}`)
    return [
      { key: [key, plain], path: `/v1/admin/${record}/${id}` },
      ...(sells && may("admin")
        ? [
            {
              key: ["entitlements", plain],
              path: `/v1/admin/billing/workspaces/${workspace}/entitlements`,
            },
          ]
        : []),
      ...(may("billing")
        ? [
            {
              key: ["stuck-payments", scope, plain],
              path: `/v1/admin/billing/workspace-operations?state=uncertain&limit=20&workspace=${workspace}`,
            },
          ]
        : []),
    ]
  }
  if (section === "errors" && id && !more) return [{ key: ["error", plain], path: `/v1/admin/support/${id}` }]
  if (section === "settings" && tab === "updates" && may("operate"))
    return [{ key: ["updates"], path: "/v1/admin/updates" }]
  if (section === "settings" && tab === "sign-in" && operator.features.includes("own_accounts") && may("admin"))
    return [{ key: ["sign-in-rules"], path: "/v1/admin/settings/sign-in" }]
  if (section === "overview" && tab === "problems" && may("operate"))
    return [
      { key: ["failed-mails"], path: "/v1/admin/transactional-mails?limit=20" },
      { key: ["stuck-jobs"], path: "/v1/admin/control-operations?state=dead_letter&limit=20" },
      ...(may("billing")
        ? [{ key: ["stuck-payments"], path: "/v1/admin/billing/workspace-operations?state=uncertain&limit=20" }]
        : []),
      { key: ["server-status"], path: "/v1/admin/status" },
    ]
  return []
}
