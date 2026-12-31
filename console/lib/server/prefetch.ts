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
import { logFailureLine } from "@/lib/log-line"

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
          logFailureLine("console prefetch failure", {
            support_reference: response.headers.get("support-reference"),
            status: response.status,
            path: path.split("/", 1)[0],
          })
        return
      }
      const body = (await response.json()) as { data?: T }
      // A wrong shape is left out like any failure: the browser asks again and shows the named error.
      return checkResponse("GET", path, body.data) ? undefined : body.data
    } catch (error) {
      logFailureLine("console prefetch unreachable", { path: path.split("/", 1)[0], cause: String(error) })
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

export const billingPath = (workspace: string) =>
  workspace === "personal" ? "billing/workspaces/personal" : `billing/workspaces/teams/${encodeURIComponent(workspace)}`

/** One read: its query key and what the query keeps, or undefined when the browser has to ask itself. */
type Read = { key: readonly unknown[]; value: Promise<unknown>; above?: true }

/**
 * What every page shows (the user menu, the workspace crumb, the quota banner), fetched once per
 * page load, not for a page opened from another. Billing is read in parallel by the selected id; it is kept
 * only when the list confirms that workspace (a stale cookie falls back to personal in the browser, which then fetches its own).
 */
const session = cache(async (): Promise<Read[]> => {
  const { workspace, get, inApp, bare } = await request()
  if (inApp) return []
  const workspaces = get<{ items: { id: string; kind: string }[] }>("workspaces").then((list) => list?.items)
  // The client configuration names the machines' domain and which features this server has.
  const configRead = get<{ features?: string[] }>("client-configuration")
  const known = served
  const clientConfig = configRead.then((config) => {
    served = config?.features ?? served
    return config
  })
  const billing = async () => {
    // On a cold start, wait for client-configuration so a server without billing is never asked for it.
    const features = known ?? (await configRead)?.features
    if (!features?.includes("billing")) return
    const [plan, all] = await Promise.all([get(billingPath(workspace)), workspaces])
    return all?.some((item) => item.id === workspace) ? plan : undefined
  }
  return [
    { key: queryKeys.me, value: get("me") },
    { key: queryKeys.workspaces, value: workspaces },
    { key: queryKeys.clientConfig, value: clientConfig },
    // Optional: the banner and the bell ride with the session, so no page asks for them again.
    ...(bare
      ? []
      : [
          { key: queryKeys.billing(workspace), value: billing() },
          { key: queryKeys.announcements, value: get("announcements") },
        ]),
  ]
})

/** Maintenance, when that is why the session could not be read. */
export async function prefetchMaintenance(): Promise<Maintenance | undefined> {
  await Promise.all((await session()).map((read) => read.value))
  return (await request()).state.maintenance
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
  /** It decides whether something stands above the page: on a slow server the page waits longer for it. */
  above?: true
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

/**
 * What the machines page shows first. Not usage: it takes ~1.7 s and would hold the whole page back; the bandwidth card
 * loads it. Shapes match the browser query functions in lib/api.ts.
 */
export const readMachinesPage = (workspace: string): PageRead[] => {
  // Each tab's first page (lib/machine-list.ts), not every machine.
  const first = (key: readonly unknown[], path: string, params: Record<string, string>): PageRead => ({
    key,
    path: `${path}?${new URLSearchParams({ workspace, ...params, limit: "50" })}`,
    select: ({ items, total }) => ({ items, total, page: 1 }),
  })
  return [
    first(queryKeys.machineList(workspace, "", {}, 1, "direct"), "machines", { source: "direct" }),
    first(queryKeys.machineList(workspace, "", {}, 1, "recipe"), "machines", { source: "recipe" }),
    first(queryKeys.services(workspace, undefined, "", 1), "services", {}),
    { key: queryKeys.tags(workspace), path: `workspaces/${encodeURIComponent(workspace)}/tags` },
    { key: queryKeys.machineOverview, path: "machines/overview" },
    { key: queryKeys.machineSummary(workspace), path: `machines/summary?${new URLSearchParams({ workspace })}` },
    readGeneration,
  ]
}

/** How long the page waits for its data. A slower answer follows in the same response, into a page that already stands. */
const patience = 300
const patienceAbove = 1_000

/** The session data, plus a page's own reads (see `WithSession`), for every console page. */
export async function prefetchSession(reads?: PageReads): Promise<{
  state: DehydratedState
  /** What had not been answered in time. */
  late: Read[]
  workspace: string
  viewer?: Viewer
  ended: boolean
}> {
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
  const own = async (read: PageRead) => {
    const result = await whole(read)
    if (!result) return
    const value = read.select ? read.select(result) : read.field ? result[read.field] : result
    if (value === undefined) return
    return read.infinite ? { pages: [value], pageParams: [""] } : value
  }
  const all: Read[] = [
    ...(await session()),
    ...list.map((read) => ({ key: read.key, value: own(read), above: read.above })),
  ]
  const queryClient = new QueryClient()
  const answered = new Set<Read>()
  const settled = Promise.all(
    all.map(async (read) => {
      const value = await read.value
      answered.add(read)
      if (value !== undefined) queryClient.setQueryData(read.key, value)
    }),
  )
  // A terminal connects with its data; every other page can stand without it.
  const within = (time: number) => new Promise((done) => setTimeout(done, time))
  const above = Promise.race([Promise.all(all.map((read) => read.above && read.value)), within(patienceAbove)])
  await (bare ? settled : Promise.race([settled, Promise.all([within(patience), above])]))
  const late = all.flatMap((read) => (answered.has(read) ? [] : [{ key: read.key, value: read.value }]))
  return { state: dehydrate(queryClient), late, workspace, viewer, ended: auth.ended }
}
