"use client"

import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query"
import { api, idempotencyKey, type Data, type Schemas } from "@/lib/api"

/*
 * Team SSO and directory sync (F19, server/docs/teams-business.md). The shape is OpenAPI's
 * TeamIdentityStatus as the server sends it (teamidentity.Status): every list is present, possibly
 * empty. Owners and admins change it (`security.manage`);
 * auditors see it.
 */

export type TeamIdentity = Schemas["TeamIdentityStatus"]
export type OidcKind = NonNullable<TeamIdentity["sso"]["oidc"]>["kind"]
export type SsoDomain = TeamIdentity["sso"]["domains"][number]
/** `role` "" means the group gives no role. */
export type DirectoryGroup = TeamIdentity["directory"]["groups"][number]

/** What the WorkOS Admin Portal opens for: verify a domain, set up SAML. */
export type PortalIntent = "domain_verification" | "sso"

/** In place of a team: the one whose setup link this browser opened. Its page has the same steps on routes of its own. */
export const linkedTeam = (team: string) => linked + team
const linked = "setup-link:"
const path = (team: string, rest = "") =>
  team.startsWith(linked)
    ? `setup-link/identity${rest}?${new URLSearchParams({ team: team.slice(linked.length) })}`
    : `teams/${encodeURIComponent(team)}/identity${rest}`
const json = { "content-type": "application/json" }

export const identityQuery = (team: string) =>
  queryOptions({
    queryKey: ["team", team, "identity"],
    queryFn: ({ signal }) => api<TeamIdentity>(path(team), { signal }),
    staleTime: 30_000,
  })

type CompanyLog = Data<"/v1/teams/{team_id}/identity/log">
export type CompanyLogEntry = CompanyLog["items"][number]

/** What the company's provider sent and how it was answered, newest first. */
export const companyLogQuery = (team: string, limit: number) =>
  infiniteQueryOptions({
    queryKey: ["team", team, "identity-log"],
    queryFn: ({ pageParam, signal }) =>
      api<CompanyLog>(
        `${path(team)}/log?${new URLSearchParams({ limit: String(limit), ...(pageParam && { cursor: pageParam }) })}`,
        { signal },
      ),
    initialPageParam: "",
    getNextPageParam: (page) => page.next_cursor || undefined,
    staleTime: 30_000,
  })

/** A one-time Admin Portal link; it returns to /team?team=<id>&tab=security. */
export const openPortal = (team: string, intent: PortalIntent) =>
  api<Data<"/v1/teams/{team_id}/identity/portal", "post">>(path(team, "/portal"), {
    method: "POST",
    headers: json,
    body: JSON.stringify({ intent }),
  })

export type SsoChange = {
  required?: boolean
  confirm?: string
  session_seconds?: number
  jit?: boolean
  allow_private_accounts?: boolean
}

const change = <T = TeamIdentity>(team: string, method: "PUT" | "POST" | "DELETE", at: string, body?: object) =>
  api<T>(path(team, `/${at}`), {
    method,
    headers: { ...json, "idempotency-key": idempotencyKey() },
    ...(body && { body: JSON.stringify(body) }),
  })

export type OidcSettings = { kind: OidcKind; address?: string; client_id: string; client_secret?: string }

export const saveOidc = (team: string, settings: OidcSettings) => change(team, "PUT", "oidc", settings)
export const removeOidc = (team: string) => change(team, "DELETE", "oidc")
/** The address of the provider's page, for a test sign-in that comes back to /login/team/<team>/callback. */
export const startOidcTest = (team: string) => change<{ url: string }>(team, "POST", "oidc/test")

const domainPath = (domain: string) => `domains/${encodeURIComponent(domain)}`
export const addDomain = (team: string, domain: string) => change(team, "POST", "domains", { domain })
export const verifyDomain = (team: string, domain: string) => change(team, "POST", `${domainPath(domain)}/verify`)
export const removeDomain = (team: string, domain: string) => change(team, "DELETE", domainPath(domain))

export const oidcNames: Record<OidcKind, string> = {
  okta: "Okta",
  microsoft: "Microsoft Entra ID",
  google: "Google Workspace",
  other: "OpenID Connect",
}

export type SetupVisit = Data<"/v1/setup-link">
/** Trades the token of a setup link for this browser's cookie, or asks with the cookie it has. */
export const openSetupLink = (token: string) =>
  token
    ? api<SetupVisit>("setup-link", { method: "POST", headers: json, body: JSON.stringify({ token }) })
    : api<SetupVisit>("setup-link")
export const finishSetup = (team: string) =>
  api<void>(`setup-link/finish?${new URLSearchParams({ team })}`, { method: "POST" })
/** The address is in this answer only. */
export const createSetupLink = (team: string, email: string) =>
  change<Data<"/v1/teams/{team_id}/identity/setup-link", "post">>(team, "POST", "setup-link", { email })
export const cancelSetupLink = (team: string) => change(team, "DELETE", "setup-link")

export const updateSso = (team: string, change: SsoChange) =>
  api<TeamIdentity>(path(team, "/sso"), {
    method: "PUT",
    headers: { ...json, "idempotency-key": idempotencyKey() },
    body: JSON.stringify(change),
  })

export const setExempt = (team: string, accountId: string, exempt: boolean) =>
  api<TeamIdentity>(path(team, "/exempt"), {
    method: "PUT",
    headers: { ...json, "idempotency-key": idempotencyKey() },
    body: JSON.stringify({ account_id: accountId, exempt }),
  })

/** The token is in this answer only. */
export const createScimToken = (team: string) =>
  change<Data<"/v1/teams/{team_id}/identity/scim/tokens", "post">>(team, "POST", "scim/tokens")
export const removeScimToken = (team: string, id: string) =>
  change(team, "DELETE", `scim/tokens/${encodeURIComponent(id)}`)
/** The JSON key file of the service account that reads the company's Google Workspace. */
export const saveGoogle = (team: string, key: string) => change(team, "PUT", "google", { key })
/** Reads it at once; confirm lets this read remove more than half of the people. */
export const readGoogle = (team: string, confirm: boolean) => change(team, "POST", "google/read", { confirm })
export const stopScim = (team: string) => change(team, "DELETE", "scim")

export const updateDirectory = (team: string, groupRoles: Record<string, string>, mappedOnly: boolean) =>
  api<TeamIdentity>(path(team, "/directory"), {
    method: "PUT",
    headers: { ...json, "idempotency-key": idempotencyKey() },
    body: JSON.stringify({ group_roles: groupRoles, mapped_only: mappedOnly }),
  })

/**
 * Who would lose access when company sign-in becomes required, or private accounts are no longer allowed (409
 * sso_review_required details); `access` are the API tokens and AI agents that wait for their person's approval then.
 */
export type SsoReview = {
  members: { account_id: string; email: string }[]
  access: { kind: "token" | "agent"; id: string; name: string; account_id: string; email: string }[]
  digest: string
}

/** WorkOS type names as people know them: "OktaSAML" → "Okta SAML", "GenericOIDC" → "OIDC". */
export function providerName(type: string): string {
  const known: Record<string, string> = {
    GenericSAML: "SAML",
    GenericOIDC: "OIDC",
    GoogleOAuth: "Google",
    MicrosoftOAuth: "Microsoft",
    AzureSAML: "Microsoft Entra ID (SAML)",
  }
  // Vendor names keep their own spelling (OneLogin, JumpCloud); only the protocol is set apart.
  return (
    known[type] ??
    type
      .replace(/V\d_\d$/, "")
      .replace(/(SAML|OIDC|OAuth)$/, " $1")
      .trim()
  )
}
