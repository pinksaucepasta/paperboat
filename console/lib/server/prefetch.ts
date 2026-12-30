import "server-only"

import { dehydrate, QueryClient, type DehydratedState } from "@tanstack/react-query"
import { cookies, headers } from "next/headers"
import { connection } from "next/server"
import { cache } from "react"
import { viewerFrom, type Viewer } from "@/lib/format"
import { queryKeys } from "@/lib/query-keys"
import { checkResponse } from "@/lib/api-validate"
import { maintenanceFrom, type Maintenance } from "@/lib/maintenance"
import { controlPlaneFetch } from "@/lib/server/control-plane"

/** What this server has, as its last answer said (it changes only with a restart): no page asks for billing without it. */
let served: string[] | undefined

const workspacePattern = /^[a-z0-9-]{1,63}$/

/**
 * Reads the control plane with the visitor's cookie, for the selected workspace. Anything that fails
 * is simply left out; the browser fetches it as before and handles errors and sign-in.
 */
const request = cache(async () => {
  // Per-request data: never part of a prerendered shell.
  await connection()
  const jar = await cookies()
  const selected = jar.get("pb-workspace")?.value
  const workspace = selected && workspacePattern.test(selected) ? selected : "personal"
  const cookie = jar.toString()
  // Set when /me answers 401: the cookie is there but the session is over. Other reads are not
  // asked: an unknown path also answers 401 (NOTES.md), and redirecting on it loops with AuthKit.
  const state: { ended: boolean; maintenance?: Maintenance } = { ended: false }

  const get = async <T>(path: string): Promise<T | undefined> => {
    if (path.startsWith("billing/") && served && !served.includes("billing")) return
    try {
      const response = await controlPlaneFetch(`/v1/${path}`, {
        headers: { accept: "application/json", cookie },
        signal: AbortSignal.timeout(3_000),
      })
      if (response.status === 401 && path === "me") state.ended = true
      if (!response.ok) {
        const maintenance = await maintenanceFrom(response)
        if (maintenance) {
          state.maintenance = maintenance
          return
        }
        // Left out for the browser to ask again; the control plane's reference ties this line to its own records.
        if (response.status >= 500)
          console.error(
            JSON.stringify({
              msg: "console prefetch failure",
              support_reference: response.headers.get("support-reference"),
              status: response.status,
              path: path.split("/", 1)[0],
            }),
          )
        return
      }
      const body = (await response.json()) as { data?: T }
      // A wrong shape is left out like any failure: the browser asks again and shows the named error.
      return checkResponse("GET", path, body.data) ? undefined : body.data
    } catch (error) {
      console.error(
        JSON.stringify({ msg: "console prefetch unreachable", path: path.split("/", 1)[0], cause: String(error) }),
      )
      return
    }
  }
  const asked = await headers()
  // The page's own query, as proxy.ts passes it on.
  const { pathname, searchParams: search } = new URL(`http://page${asked.get("x-pb-path") ?? "/"}`)
  // A terminal's page has no user menu, banners or bell.
  const bare = pathname.startsWith("/terminals/")
  // A page opened from another by a click: the browser holds the session, shows what it knows of the page at once and
  // asks for the rest itself (WithSession's shell), so nothing is read here as well.
  const inApp = asked.get("sec-fetch-dest") === "empty"
  // The browser keeps its time zone in pb-tz (Providers); with the locale it lets the server write dates as the browser will.
  const viewer = viewerFrom(jar.get("pb-tz")?.value, asked.get("accept-language"))
  return { workspace, get, viewer, state, inApp, search, bare }
})

type Session = {
  me?: unknown
  workspaces?: { items: { id: string; kind: string }[] }
  billing?: unknown
  clientConfig?: unknown
  announcements?: unknown
}

export const billingPath = (workspace: string) =>
  workspace === "personal" ? "billing/workspaces/personal" : `billing/workspaces/teams/${encodeURIComponent(workspace)}`

/**
 * What every page shows (the user menu, the workspace crumb, the quota banner), fetched once per
 * page load, not for a page opened from another. Billing is read in parallel by the selected id; it is kept
 * only when the list confirms that workspace (a stale cookie falls back to personal in the browser, which then fetches its own).
 */
const session = cache(async (): Promise<Session & { workspace: string }> => {
  const { workspace, get, inApp, bare } = await request()
  if (inApp) return { workspace }
  // The client configuration names the machines' domain and which features this server has.
  const configRead = get<{ features?: string[] }>("client-configuration")
  const billingFor = (features?: string[]) =>
    !bare && features?.includes("billing") ? get(billingPath(workspace)) : undefined
  const [me, workspaces, billing, clientConfig, announcements] = await Promise.all([
    get("me"),
    get<NonNullable<Session["workspaces"]>>("workspaces"),
    // On a cold start, wait for client-configuration so a server without billing is never asked for it.
    served === undefined
      ? configRead.then((config) => {
          if (config?.features) served = config.features
          return billingFor(config?.features)
        })
      : billingFor(served),
    configRead,
    // Optional: the banner and the bell ride with the session, so no page asks for them again.
    bare ? undefined : get("announcements"),
  ])
  served = clientConfig?.features ?? served
  const confirmed = workspaces?.items.some((item) => item.id === workspace)
  return confirmed
    ? { workspace, me, workspaces, billing, clientConfig, announcements }
    : { workspace, me, workspaces, clientConfig, announcements }
})

/** Maintenance, when that is why the session could not be read. */
export async function prefetchMaintenance(): Promise<Maintenance | undefined> {
  await session()
  return (await request()).state.maintenance
}

function seed(
  queryClient: QueryClient,
  workspace: string,
  { me, workspaces, billing, clientConfig, announcements }: Session,
) {
  if (me) queryClient.setQueryData(queryKeys.me, me)
  if (clientConfig) queryClient.setQueryData(queryKeys.clientConfig, clientConfig)
  if (announcements) queryClient.setQueryData(queryKeys.announcements, announcements)
  if (workspaces) queryClient.setQueryData(queryKeys.workspaces, workspaces.items)
  if (billing) queryClient.setQueryData(queryKeys.billing(workspace), billing)
}

/**
 * A page's own first read: its query key, its control-plane path, the field the browser query keeps,
 * and `infinite` for a paged list read with useInfiniteQuery (seeded as its first page).
 */
export type PageRead = {
  key: readonly unknown[]
  path: string
  field?: string
  infinite?: boolean
  /** Shapes the response as the browser query's queryFn does, when that's more than one field. */
  select?: (data: Record<string, unknown>) => unknown
  /** Lists the browser query reads with it, by the field each fills (a team's members). A list longer than one page is left to the browser. */
  lists?: Record<string, string>
}

/** A page's first reads, for the selected workspace and the page's own query (`?machine=`). */
export type PageReads = (workspace: string, search: URLSearchParams) => PageRead[]

/** One machine, as machineQuery keeps it. */
export const readMachine = (id: string): PageRead => ({
  key: queryKeys.machine(id),
  path: `machines/${encodeURIComponent(id)}`,
})

/** Where the wait for changes starts (lib/presence-live.ts), read with a page that shows which machines are online. */
export const readGeneration: PageRead = { key: queryKeys.presence, path: "machines/events", field: "generation" }

/** The workspace's machines, as machinesQuery keeps them; more than one page of them is left to the browser. */
export const readMachines = (workspace: string): PageRead => ({
  key: queryKeys.machines(workspace),
  path: `machines?${new URLSearchParams({ workspace, limit: "200", offset: "0" })}`,
  select: (data) => {
    const { items, pagination } = data as { items: unknown[] | null; pagination: { total: number } }
    const got = items ?? []
    return got.length < pagination.total ? undefined : { items: got, total: pagination.total, complete: true }
  },
})

/** The session data, plus a page's own reads (see `WithSession`), for every console page. */
export async function prefetchSession(
  reads?: PageReads,
): Promise<{ state: DehydratedState; workspace: string; viewer?: Viewer; ended: boolean }> {
  const { workspace, get, viewer, search, inApp, bare, state: auth } = await request()
  // A terminal has no shell that could ask.
  const list = (inApp && !bare ? undefined : reads?.(workspace, search)) ?? []
  const whole = async ({ path, lists }: PageRead) => {
    if (!lists) return get<Record<string, unknown>>(path) // as it is: some answers are plain lists
    const [result, ...pages] = await Promise.all([
      get<Record<string, unknown>>(path),
      ...Object.values(lists).map((each) => get<{ items: unknown[]; next_cursor?: string }>(each)),
    ])
    if (!result || pages.some((page) => !page || page.next_cursor)) return
    return { ...result, ...Object.fromEntries(Object.keys(lists).map((field, index) => [field, pages[index]!.items])) }
  }
  const [data, ...results] = await Promise.all([session(), ...list.map(whole)])
  const queryClient = new QueryClient()
  seed(queryClient, workspace, data)
  list.forEach((read, index) => {
    const result = results[index]
    if (!result) return
    const value = read.select ? read.select(result) : read.field ? result[read.field] : result
    if (value === undefined) return
    queryClient.setQueryData(read.key, read.infinite ? { pages: [value], pageParams: [""] } : value)
  })
  return { state: dehydrate(queryClient), workspace, viewer, ended: auth.ended }
}

/**
 * Fetches what the machines page shows first, so its HTML arrives filled in (as Tailscale's does)
 * instead of loading in the browser afterwards.
 */
export async function prefetchMachinesPage(): Promise<{ state: DehydratedState; workspace: string }> {
  const { workspace, get, inApp } = await request()
  const queryClient = new QueryClient()
  if (inApp) return { state: dehydrate(queryClient), workspace }

  // Not usage: it takes ~1.7 s and would hold the whole page back; the bandwidth card loads it.
  const page = (path: string, params: Record<string, string>) =>
    get<{ items: unknown[]; total: number }>(`${path}?${new URLSearchParams({ workspace, ...params, limit: "50" })}`)
  const [data, direct, recipe, services, tags, overview, summary, presence] = await Promise.all([
    session(),
    // Each tab's first page (lib/machine-list.ts), not every machine.
    page("machines", { source: "direct" }),
    page("machines", { source: "recipe" }),
    page("services", {}),
    get(`workspaces/${encodeURIComponent(workspace)}/tags`),
    get("machines/overview"),
    get(`machines/summary?${new URLSearchParams({ workspace })}`),
    get<{ generation: string }>(readGeneration.path),
  ])

  // Shapes match the browser query functions in lib/api.ts.
  seed(queryClient, workspace, data)
  if (overview) queryClient.setQueryData(queryKeys.machineOverview, overview)
  if (presence) queryClient.setQueryData(queryKeys.presence, presence.generation)
  if (summary) queryClient.setQueryData(queryKeys.machineSummary(workspace), summary)
  if (tags) queryClient.setQueryData(queryKeys.tags(workspace), tags)
  const first = (key: readonly unknown[], list?: { items: unknown[]; total: number }) =>
    list && queryClient.setQueryData(key, { items: list.items, total: list.total, page: 1 })
  first(queryKeys.machineList(workspace, "", {}, 1, "direct"), direct)
  first(queryKeys.machineList(workspace, "", {}, 1, "recipe"), recipe)
  first(queryKeys.services(workspace, undefined, "", 1), services)
  return { state: dehydrate(queryClient), workspace }
}
