import { queryOptions } from "@tanstack/react-query"
import { accountCall } from "@/lib/accounts"
import { api, type Data } from "@/lib/api"
import { teamSignInPath } from "@/lib/api-error"
import { providerPage } from "@/lib/provider-page"
import { safeReturnPath } from "@/lib/return-path"

// A team's company sign-in (/login/team/<team>): what this visitor can do there, and the way to the company and back.

export type Entrance = Data<"/v1/auth/teams/{team_id}">
export type CompanySignIn = Data<"/v1/auth/teams/{team_id}/callback", "post">

const path = (team: string) => `auth/teams/${encodeURIComponent(team)}`

export const entranceQuery = (team: string, invitation?: string) =>
  queryOptions({
    queryKey: ["team-entrance", team, invitation],
    queryFn: ({ signal }) =>
      api<Entrance>(`${path(team)}${invitation ? `?invitation=${encodeURIComponent(invitation)}` : ""}`, { signal }),
    // The team is adding this person: a moment, or a few while the seat is bought.
    refetchInterval: (query) => (query.state.data?.next === "joining" ? 3000 : false),
    staleTime: 0,
  })

/** The team whose company signs in people with this work address. Only the address's domain leaves the page. */
export const teamOfEmail = (email: string) =>
  api<Data<"/v1/auth/teams">>(
    `auth/teams?${new URLSearchParams({ domain: email.slice(email.lastIndexOf("@") + 1).trim() })}`,
  )

const afterKey = (team: string) => `pb-after-company:${team}`

/** Where the person was headed when they opened the team's link. */
export const afterCompany = (team: string) => safeReturnPath(sessionStorage.getItem(afterKey(team)))

/** Leaves for the company's own page, with the account that is open here (`this`) or the one of the work address (`work`). */
export async function startCompany(entrance: Entrance, account: "this" | "work", after?: string, invitation?: string) {
  const team = entrance.team_id
  if (entrance.kind === "saml") {
    const back = new URLSearchParams({ team, return_to: teamSignInPath(team, after) })
    window.location.assign(`/auth/sign-in?${back}`)
    return
  }
  const { url } = await accountCall<{ url: string }>("POST", `teams/${encodeURIComponent(team)}/start`, {
    account,
    ...(invitation && { invitation }),
  })
  const page = providerPage(url)
  rememberSetup(false)
  if (after) sessionStorage.setItem(afterKey(team), after)
  else sessionStorage.removeItem(afterKey(team))
  window.location.assign(page)
}

/** The page of a team's setup link, with its first parameter. */
export const setupPage = "/setup?link=open"
const setupTest = "pb-setup-test"
/** Notes for the way back from the company whether the test began on the setup page. */
export function rememberSetup(on: boolean) {
  if (on) sessionStorage.setItem(setupTest, "1")
  else sessionStorage.removeItem(setupTest)
}
export const testedFromSetup = () => typeof window !== "undefined" && sessionStorage.getItem(setupTest) === "1"
