import { afterEach, expect, mock, test } from "bun:test"
import { ApiError, teamSignInPath, teamToSignIn } from "@/lib/api-error"

mock.module("server-only", () => ({}))
mock.module("next/server", () => ({ connection: async () => {} }))
process.env.PAPERBOAT_SERVER_URL = "http://control.example.test"
process.env.WORKOS_REDIRECT_URI = "https://console.example.test/auth/callback"
process.env.WORKOS_CLIENT_ID = "client_test"
const { GET } = await import("@/app/auth/sign-in/route")

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

/** The control plane, whose team "acme" signs in with SAML and "okta" with its own provider. */
function control() {
  globalThis.fetch = (async (input: string | URL | Request) => {
    const { pathname } = new URL(input instanceof Request ? input.url : input)
    const data = (value: object) => Response.json({ data: value })
    if (pathname === "/v1/client-configuration") return data({ features: [] })
    if (pathname === "/v1/auth/workos/state") return data({ state: "state_1" })
    if (pathname === "/v1/auth/teams/acme/start") return data({ organization: "org_acme" })
    if (pathname === "/v1/auth/teams/okta/start") return data({ url: "https://idp.example.test/authorize" })
    return new Response("{}", { status: 404 })
  }) as unknown as typeof fetch
}

async function leavesFor(query: string, site?: string) {
  control()
  const response = await GET(
    new Request(`https://console.example.test/auth/sign-in${query}`, {
      headers: site ? { "sec-fetch-site": site } : {},
    }),
  )
  return new URL(response.headers.get("location") ?? "", "https://console.example.test")
}

test("a SAML team's people go to its organization, everybody else to the usual page", async () => {
  const saml = await leavesFor("?team=acme", "same-origin")
  expect(saml.searchParams.get("organization_id")).toBe("org_acme")
  expect(saml.searchParams.has("provider")).toBe(false)
  expect((await leavesFor("", "same-origin")).searchParams.get("provider")).toBe("authkit")
})

test("a link on another site or in a mail opens no team's company", async () => {
  for (const site of ["cross-site", "same-site", "none", undefined]) {
    const address = await leavesFor("?team=acme", site)
    expect(address.searchParams.has("organization_id")).toBe(false)
    expect(address.searchParams.get("provider")).toBe("authkit")
  }
})

test("a team without SAML is not signed in there", async () => {
  for (const team of ["okta", "nobody"])
    expect((await leavesFor(`?team=${team}`, "same-origin")).pathname).toBe("/auth/failed")
})

test("only a refusal that names the team leads to its page, and back to where the person was", () => {
  expect(teamToSignIn(new ApiError(403, "team_sso_required", "", { team_id: "acme" }))).toBe("acme")
  expect(teamToSignIn(new ApiError(403, "team_sso_required", ""))).toBeUndefined()
  expect(teamToSignIn(new ApiError(403, "forbidden", "", { team_id: "acme" }))).toBeUndefined()
  expect(teamSignInPath("a/b", "/r/1?x=1")).toBe("/login/team/a%2Fb?return_to=%2Fr%2F1%3Fx%3D1")
})
