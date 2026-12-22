"use client"

import { DeviceIcon } from "@/components/device-icon"
import { LaptopIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue, useState } from "react"
import {
  MACHINE_PRESENCE_POLL_MS,
  useApiQuery,
  machineOwner,
  machineSummaryQuery,
  meQuery,
  useRunning,
  useWorkspace,
  type Machine,
  type Me,
  type RunningCounts,
} from "@/lib/api"
import { formatPlatform } from "@/lib/format"
import { cursorPageSize } from "@/lib/cursor-pages"
import { reachLabel } from "@/lib/machine-reach"
import { filterKeys, parseQuery, withFilter, type FilterKey, type Filters } from "@/lib/machine-filter"
import { machineListQuery, type MachineSource } from "@/lib/machine-list"
import { appListQuery } from "@/lib/app-list"
import { shownTabs, type MachineTab } from "@/lib/machine-tab"
import { tagsLive, tagsQuery } from "@/lib/policy"
import { servicesQuery } from "@/lib/services"
import { useLastCount } from "@/lib/last-count"
import { useWorkspaceId } from "@/lib/workspace"
import { ListPager } from "@/components/list-pager"
import { TagChips } from "@/components/machine-tags"
import { AddMachineDialog } from "@/components/add-machine-dialog"
import { AppRow } from "@/components/app-rows"
import { MachineRowMenus } from "@/components/machine-actions"
import { useMachineQuery, useMachineUrl } from "@/components/machine-query"
import { MachineAddressStack } from "@/components/machine-address"
import { InfoTip } from "@/components/info-tip"
import { ListToolbar, openedUrl, UrlValues } from "@/components/list-toolbar"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { MachineUpdate } from "@/components/machine-update"
import { MachineDot, machineVersion, type Letters } from "@/components/machine-status"
import { ServicesView } from "@/components/services/services-view"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { LoadError } from "@/components/load-error"
import { TableRowsSkeleton } from "@/components/skeletons"

export function MachineTable() {
  const { data: me } = useApiQuery(meQuery)
  const { data: running, isError: runningFailed } = useRunning()
  const workspace = useWorkspace()
  const [query, setQuery] = useMachineQuery()
  const parsed = parseQuery(useDeferredValue(query))
  const keys: FilterKey[] = [
    "status",
    "os",
    ...(tagsLive ? (["tag"] as const) : []),
    ...(workspace?.kind === "personal" ? (["owner"] as const) : []),
  ]
  const workspaceTags = useApiQuery(tagsQuery(workspace?.id ?? ""))
  const tags = Object.fromEntries(
    (workspaceTags.data?.tags ?? []).map((tag) => tag.name.replace(/^tag:/, "")).map((name) => [name, name]),
  )
  const applied = (Object.entries(parsed.filters) as [FilterKey, string][]).filter(([key]) => keys.includes(key))
  const filtered = Boolean(parsed.text) || applied.length > 0
  const [tab, setTab] = useTab()
  const pages = usePages(query, tab)
  // Every tab is listed with the same search and filters: the other tab's first page gives its count.
  const filters = Object.fromEntries(applied)
  const direct = useMachineList(workspace?.id, parsed.text, filters, tab === "direct" ? pages.page : 1, "direct", tab === "direct")
  const recipe = useMachineList(workspace?.id, parsed.text, filters, tab === "recipes" ? pages.page : 1, "recipe", tab === "recipes")
  const machines = tab === "recipes" ? recipe : direct
  const list = machines
  const recipeTab = tab === "recipes"
  // Phones and TVs signed in with the app are devices too: rows of the Devices list, after the machines. They belong
  // to the account (a team workspace has none) and have none of a machine's states, so the filters leave them out, but for the one that asks for phones.
  const apps = useAppList(workspace?.id, parsed.text, workspace?.kind !== "team" && !recipeTab && applied.every(([key, value]) => key === "os" && value === "phone"))
  const lastPage = Boolean(direct.data) && direct.data!.page * cursorPageSize >= direct.data!.total
  const appRows = !recipeTab && lastPage ? (apps?.items ?? []) : []
  // The Services tab has a search of its own, so its count is always of every service.
  const services = useApiQuery(servicesQuery(workspace?.id ?? "", undefined, "", 1))
  const titles = { direct: "Devices", recipes: "Recipe machines", services: "Services" }
  const totals = {
    direct: direct.data && direct.data.total + (apps?.total ?? 0),
    recipes: recipe.data?.total,
    services: services.data?.total,
  }
  const failed = { direct: direct.isError, recipes: recipe.isError, services: services.isError }
  const tabs = shownTabs(tab, filtered, { total: totals.recipes, isError: recipe.isError }).map((id) => ({
    id,
    title: titles[id],
    // A total that failed to load shows no number, rather than one that never arrives.
    ...(totals[id] === undefined && failed[id] ? {} : { count: totals[id] }),
  }))
  const { isPending, isError, error, refetch } = list
  // The cards' count (already loaded with them, and refreshed by them) sizes the loading rows.
  const summary = useApiQuery({ ...machineSummaryQuery(workspace?.id ?? ""), enabled: Boolean(workspace), refetchInterval: false })
  const shown = machines.data?.items
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(
    `machines:${workspaceId}:${tab}:${query}:${pages.page}`,
    shown && shown.length + appRows.length,
  )
  const total = list.data?.total ?? 0
  // Phones match a search too, so the count is of everything listed.
  const shownTotal = totals[tab] ?? total
  const url = useMachineUrl()

  if (tab === "services")
    return (
      <section id="machines-table" className="flex scroll-mt-16 flex-col gap-3">
        {/* Wrapped as on the other tabs: the same tab bar stays, and with it the keyboard's focus. */}
        <div className="mb-3">
          <PageTabs id="machines" label="Machines" tabs={tabs} value={tab} onChange={setTab} />
        </div>
        <div {...tabPanelProps(tab, "machines")}>
          <UrlValues key={url.search} search={url.search}>
            <ServicesView />
          </UrlValues>
        </div>
      </section>
    )

  return (
    <section id="machines-table" className="flex scroll-mt-16 flex-col gap-3">
      <div className="mb-3">
        <PageTabs id="machines" label="Machines" tabs={tabs} value={tab} onChange={setTab} />
      </div>
      <ListToolbar
        search={{ value: query, onChange: setQuery, placeholder: "Search devices" }}
        filters={keys.map((key) => ({
          key,
          label: filterKeys[key].label,
          value: parsed.filters[key],
          options: key === "tag" ? tags : filterKeys[key].options,
          onChange: (value) => setQuery(withFilter(query, key, value)),
        }))}
        summary={list.data && `${shownTotal} ${shownTotal === 1 ? "device" : "devices"}`}
      >
        <AddMachineDialog />
      </ListToolbar>

      <div {...tabPanelProps(tab, "machines")}>
        {/* Fixed column widths: loading data (or a long name) never moves the columns. */}
        <table className="w-full table-fixed text-sm">
          <colgroup>
            <col />
            {recipeTab && <col className="hidden w-[16%] md:table-column" />}
            <col className="hidden w-[32%] md:table-column lg:w-[28%]" />
            <col className="hidden w-[20%] lg:table-column" />
            <col className="hidden w-[15%] lg:table-column" />
            <col className="w-20" />
          </colgroup>
          <thead className="border-b border-divider text-left text-xs text-muted-foreground">
            <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
              <th>{recipeTab ? "Machine" : "Device"}</th>
              {recipeTab && <th className="hidden md:table-cell">Recipe</th>}
              <th className="hidden md:table-cell">
                <span className="inline-flex items-center gap-1">
                  <span className="trim-cap">Address</span>
                  <InfoTip label="About addresses">
                    Open it from any of your machines with Paperboat, by name or IP.
                  </InfoTip>
                </span>
              </th>
              <th className="hidden lg:table-cell">Running</th>
              <th className="hidden lg:table-cell">Version</th>
              <th aria-label="Actions" />
            </tr>
          </thead>
          <tbody className="divide-y divide-divider">
            {isPending && (
              <TableRowsSkeleton
                rows={lastRows ?? Math.min(summary.data?.total ?? 5, cursorPageSize)}
                columns={[
                  { bar: "w-28", dot: true },
                  ...(recipeTab ? [{ className: "hidden md:table-cell", bar: "w-20" }] : []),
                  { className: "hidden md:table-cell", bar: "w-40", second: "w-24" },
                  { className: "hidden lg:table-cell", bar: "w-32" },
                  { className: "hidden lg:table-cell", bar: "w-24", second: "w-20" },
                  { empty: true },
                ]}
              />
            )}
            {shown?.map((machine) => (
              <MachineRow
                key={machine.id}
                machine={machine}
                letters={appRows.length > 0 ? "mixed" : "small"}
                me={me}
                showRecipe={recipeTab}
                running={
                  runningFailed
                    ? null
                    : running && (running.counts.get(machine.id) ?? (running.truncated ? null : idle))
                }
              />
            ))}
            {appRows.map((app) => (
              <AppRow key={app.id} app={app} />
            ))}
          </tbody>
        </table>
        {isError && <LoadError what="machines" error={error} retry={() => refetch()} />}
        {list.data && <ListPager page={list.data.page} size={cursorPageSize} total={total} go={pages.go} />}
        {list.data && total === 0 && !filtered && !apps?.total && (
          <NoMachinesInTab tab={tab} otherTotal={(recipeTab ? direct : recipe).data?.total ?? 0} />
        )}
        {list.data && total === 0 && filtered && !appRows.length && (
          <p className="py-12 text-center text-sm text-muted-foreground">No devices match</p>
        )}
      </div>
    </section>
  )
}

function useMachineList(
  workspace: string | undefined,
  text: string,
  filters: Filters,
  page: number,
  source: MachineSource,
  open: boolean,
) {
  return useApiQuery({
    ...machineListQuery(workspace ?? "", text, filters, page, source),
    enabled: Boolean(workspace),
    // The other tab only shows its count.
    ...(!open && { refetchInterval: 30_000 }),
  })
}

function useAppList(workspace: string | undefined, text: string, enabled: boolean) {
  const { data } = useApiQuery({
    ...appListQuery(workspace ?? "", text),
    enabled: enabled && Boolean(workspace),
    // Most accounts have no phone: nothing to keep live, only a first sign-in to notice.
    refetchInterval: (query) => (query.state.data?.total === 0 ? 30_000 : MACHINE_PRESENCE_POLL_MS),
  })
  // A query that is off still returns what it loaded before: phones would stay under a filter they do not match.
  return enabled ? data : undefined
}

const idle: RunningCounts = { terminals: 0, tunnels: 0, previews: 0 }

function MachineRow({
  machine,
  letters,
  me,
  showRecipe,
  running,
}: {
  machine: Machine
  /** Phones in the same list have names of their own; the dots keep one line for all of them. */
  letters: Letters
  me: Me | undefined
  showRecipe: boolean
  /** Undefined while loading, null when the counts could not be loaded. */
  running: RunningCounts | null | undefined
}) {
  const owner = machineOwner(machine, me)
  const subtitle = owner === "shared" ? "Shared with you" : undefined
  // Right-clicking anywhere on the row opens the same menu as its "…" button.
  return (
    <MachineRowMenus
      machine={machine}
      row={(actions) => (
        <tr className="group relative transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3">
          <td>
            <div className="flex h-[1lh] min-w-0 items-center gap-2">
              <DeviceIcon type={machine.device_type} />
              <Link href={`/machines/${machine.id}`} className="min-w-0 font-medium after:absolute after:inset-0">
                <span className="block truncate-x trim-cap">{machine.alias}</span>
              </Link>
              <MachineDot machine={machine} letters={letters} />
              {/* Above the row's link overlay, so a tag filters instead of opening the machine. */}
              <TagChips tags={machine.tags} className="relative z-10 hidden max-w-1/2 shrink-0 flex-nowrap overflow-hidden sm:inline-flex" />
            </div>
            {subtitle && <div className="truncate text-xs text-muted-foreground">{subtitle}</div>}
          </td>
          {showRecipe && (
            <td className="hidden md:table-cell">
              {machine.recipe && (
                // Above the row's link overlay, so it opens the recipe instead of the machine.
                <Link
                  href={`/recipes/${encodeURIComponent(machine.recipe)}`}
                  className="relative z-10 block truncate text-muted-foreground hover:text-foreground hover:underline"
                >
                  {machine.recipe}
                </Link>
              )}
            </td>
          )}
          <td className="hidden md:table-cell">
            <MachineAddressStack machine={machine} />
          </td>
          <td className="hidden lg:table-cell">
            {machine.reach ? (
              <span className="block truncate text-muted-foreground">{reachLabel(machine.reach)}</span>
            ) : (
              <Running counts={running} />
            )}
          </td>
          <td className="hidden whitespace-nowrap lg:table-cell">
            {!machine.reach && (
              <>
                <span className="inline-flex items-center gap-1.5 font-mono text-code text-muted-foreground">
                  {machineVersion(machine)}
                  <MachineUpdate machine={machine} />
                </span>
                <div className="text-xs text-muted-foreground">
                  {formatPlatform(machine.platform)}{" "}
                  <span className="text-muted-foreground/70">{machine.architecture}</span>
                </div>
              </>
            )}
          </td>
          <td className="text-right">{actions}</td>
        </tr>
      )}
    />
  )
}

const runningKinds = [
  { key: "terminals", short: "term", one: "terminal", many: "terminals" },
  { key: "tunnels", short: "tun", one: "tunnel", many: "tunnels" },
  { key: "previews", short: "prev", one: "preview", many: "previews" },
] as const

/** What the machine is running, abbreviated on one line, every kind always shown; full words on hover. */
function Running({ counts }: { counts: RunningCounts | null | undefined }) {
  if (counts === undefined) return <Skeleton className="h-4 w-32" />
  if (counts === null) return <span className="text-muted-foreground">—</span>
  const full = runningKinds
    .map((kind) => `${counts[kind.key]} ${counts[kind.key] === 1 ? kind.one : kind.many}`)
    .join(", ")
  return (
    <Tooltip>
      <TooltipTrigger
        render={<span className="relative z-10 whitespace-nowrap text-muted-foreground" aria-label={full} />}
      >
        {runningKinds.map((kind, index) => (
          <span key={kind.key}>
            {index > 0 && " · "}
            <span className={counts[kind.key] > 0 ? "text-foreground" : undefined}>{counts[kind.key]}</span>{" "}
            {kind.short}
          </span>
        ))}
      </TooltipTrigger>
      <TooltipContent>{full}</TooltipContent>
    </Tooltip>
  )
}

/** The empty tab with no search: the first-machine prompt only when the account has no machines at all. */
function NoMachinesInTab({ tab, otherTotal }: { tab: MachineTab; otherTotal: number }) {
  if (tab === "direct" && otherTotal === 0) return <NoMachines />
  const text =
    tab === "direct" ? "All your machines were added through recipes" : "No machines were added through a recipe"
  return <p className="py-12 text-center text-sm text-muted-foreground">{text}</p>
}

function NoMachines() {
  const workspace = useWorkspace()
  const team = workspace?.kind === "team"
  return (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <LaptopIcon />
        </EmptyMedia>
        <EmptyTitle>{team ? `No machines in ${workspace.name} yet` : "Add your first machine"}</EmptyTitle>
        {!team && <EmptyDescription>Run one command on a computer to add it.</EmptyDescription>}
      </EmptyHeader>
      <EmptyContent>
        <AddMachineDialog />
      </EmptyContent>
    </Empty>
  )
}

/**
 * The table's page, in the URL (?page=) so a page can be shared and survives a reload. A new
 * search, filter or tab starts again at page 1; a page past the end shows the last one (the
 * server's cursor stops there).
 */
function usePages(query: string, tab: MachineTab) {
  const url = useMachineUrl()
  // The page shown is chosen here and written to the URL; the URL's page applies when the page is
  // opened (a new `url`) and the search and tab are still the URL's. A new search or tab starts at page 1.
  const [chosen, setChosen] = useState<{ query: string; tab: MachineTab; page: number; url: typeof url } | null>(null)
  const same = (q: string, t: MachineTab, page: number) => (q === query && t === tab ? page : 1)
  const wanted = chosen?.url === url ? same(chosen.query, chosen.tab, chosen.page) : same(url.q, url.tab, url.page)
  const page = Math.max(1, wanted)
  const go = (next: number) => {
    setChosen({ query, tab, page: next, url })
    const address = new URL(window.location.href)
    if (next > 1) address.searchParams.set("page", String(next))
    else address.searchParams.delete("page")
    window.history.replaceState(null, "", address)
    document.getElementById("machines-table")?.scrollIntoView({ block: "start" })
  }
  return { page, go }
}

/** The selected tab, in the URL (?tab=; the Devices tab has no parameter); switching starts at page 1. */
function useTab(): [MachineTab, (tab: MachineTab) => void] {
  const { tab } = useMachineUrl()
  const select = (next: MachineTab) => {
    const address = new URL(window.location.href)
    if (next !== "direct") address.searchParams.set("tab", next)
    else address.searchParams.delete("tab")
    address.searchParams.delete("page")
    // A search or an open service belongs to its own kind of list: machines, or services.
    if ((next === "services") !== (tab === "services")) ["q", "service"].forEach((key) => address.searchParams.delete(key))
    window.history.replaceState(null, "", address)
    openedUrl(address.href)
  }
  return [tab, select]
}
