"use client"

import { cn } from "@/lib/utils"
import { DeviceIcon } from "@/components/device-icon"
import { LaptopIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue, useState } from "react"
import {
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
import { isPhone } from "@/lib/phones"
import { machineUrl, shownTabs, type MachineTab } from "@/lib/machine-tab"
import { tagsLive, tagsQuery } from "@/lib/policy"
import { servicesQuery } from "@/lib/services"
import { useLastCount } from "@/lib/last-count"
import { useShellHtml } from "@/lib/use-shell-state"
import { useWorkspaceId } from "@/lib/workspace"
import { ListPager } from "@/components/list-pager"
import { TagChips } from "@/components/machine-tags"
import { AddMachineDialog } from "@/components/add-machine-dialog"
import { MachineRowMenus } from "@/components/machine-actions"
import { MachineQueryProvider, useMachineQuery, useMachineUrl } from "@/components/machine-query"
import { MachineIP, MachineNameAddress } from "@/components/machine-address"
import { InfoTip } from "@/components/info-tip"
import { ListToolbar, openedUrl, UrlValues } from "@/components/list-toolbar"
import { PhoneRow } from "@/components/phone-rows"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { MachineUpdate } from "@/components/machine-update"
import { MachineDot, machineVersion } from "@/components/machine-status"
import { type Letters } from "@/components/status-dot"
import { useExitNodes } from "@/components/services/exit-nodes"
import { ServicesView } from "@/components/services/services-view"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { LoadError } from "@/components/load-error"
import { ShellTab } from "@/components/shell-scripts"
import { TableRowsSkeleton } from "@/components/skeletons"
import { ListHead, ListRow, ListTable } from "@/components/list-table"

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
  const direct = useMachineList(
    workspace?.id,
    parsed.text,
    filters,
    tab === "direct" ? pages.page : 1,
    "direct",
    tab === "direct",
  )
  const recipe = useMachineList(
    workspace?.id,
    parsed.text,
    filters,
    tab === "recipes" ? pages.page : 1,
    "recipe",
    tab === "recipes",
  )
  const machines = tab === "recipes" ? recipe : direct
  const list = machines
  const recipeTab = tab === "recipes"
  // The Services tab has a search of its own, so its count is always of every service.
  const services = useApiQuery(servicesQuery(workspace?.id ?? "", undefined, "", 1))
  const exits = useExitNodes(tab === "services").items.length
  const titles = { direct: "Machines", recipes: "From recipes", services: "Services" }
  const totals = {
    direct: direct.data?.total,
    recipes: recipe.data?.total,
    services: services.data && services.data.total + exits,
  }
  const failed = { direct: direct.isError, recipes: recipe.isError, services: services.isError }
  // Until its list answers, or when it does not, the recipes tab is there if it was the last time: the tabs hold still.
  const lastRecipes = useLastCount(`machines-recipes:${workspace?.id ?? ""}`, filtered ? undefined : totals.recipes)
  const tabs = shownTabs(tab, filtered, totals.recipes ?? lastRecipes).map((id) => ({
    id,
    title: titles[id],
    // A total that failed to load shows no number, rather than one that never arrives.
    count: totals[id] ?? (failed[id] ? null : undefined),
  }))
  const { isPending, isError, error, refetch } = list
  // The cards' count (already loaded with them, and refreshed by them) sizes the loading rows.
  const summary = useApiQuery({
    ...machineSummaryQuery(workspace?.id ?? ""),
    enabled: Boolean(workspace),
    refetchInterval: false,
  })
  const shown = machines.data?.items
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(`machines:${workspaceId}:${tab}:${query}:${pages.page}`, shown?.length)
  const total = list.data?.total ?? 0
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
        search={{ value: query, onChange: setQuery, placeholder: "Search machines" }}
        filters={keys.map((key) => ({
          key,
          label: filterKeys[key].label,
          value: parsed.filters[key],
          options: key === "tag" ? tags : filterKeys[key].options,
          onChange: (value) => setQuery(withFilter(query, key, value)),
        }))}
        summary={list.data && `${total} ${total === 1 ? "machine" : "machines"}`}
      >
        <AddMachineDialog />
      </ListToolbar>

      <div {...tabPanelProps(tab, "machines")}>
        {/* Fixed column widths: loading data (or a long name) never moves the columns. */}
        <ListTable>
          <colgroup>
            <col />
            {recipeTab && <col className="hidden w-[16%] md:table-column" />}
            <col className={cn("hidden md:table-column xl:w-60", recipeTab ? "w-[30%]" : "w-[36%]")} />
            {!recipeTab && <col className="hidden w-40 min-[1400px]:table-column" />}
            <col className="hidden w-36 xl:table-column" />
            <col className={cn("hidden w-28", recipeTab ? "xl:table-column" : "lg:table-column")} />
            {!recipeTab && <col className="hidden w-36 min-[1400px]:table-column" />}
            <col className="w-20" />
          </colgroup>
          <ListHead>
            <th>Machine</th>
            {recipeTab && <th className="hidden md:table-cell">Recipe</th>}
            <th className="hidden md:table-cell">
              <span className="inline-flex items-center gap-1">
                <span className="trim-cap">Address</span>
                <InfoTip label="About addresses">
                  The name works everywhere, the IP on computers running pb. The IP for a phone is in the machine’s
                  details.
                </InfoTip>
              </span>
            </th>
            {!recipeTab && <th className="hidden min-[1400px]:table-cell">IP</th>}
            <th className="hidden xl:table-cell">Running</th>
            <th className={cn("hidden", recipeTab ? "xl:table-cell" : "lg:table-cell")}>Version</th>
            {!recipeTab && <th className="hidden min-[1400px]:table-cell">System</th>}
            <th aria-label="Actions" />
          </ListHead>
          <tbody className="divide-y divide-divider">
            {isPending && (
              <TableRowsSkeleton
                list={`machines:{workspace}:${tab}:{q}:{page}`}
                rows={lastRows ?? Math.min(summary.data?.total ?? 5, cursorPageSize)}
                columns={[
                  { bar: "w-28", dot: true },
                  ...(recipeTab ? [{ className: "hidden md:table-cell", bar: "w-20" }] : []),
                  { className: "hidden md:table-cell", bar: "w-40" },
                  ...(recipeTab ? [] : [{ className: "hidden min-[1400px]:table-cell", bar: "w-24" }]),
                  { className: "hidden xl:table-cell", bar: "w-32" },
                  { className: cn("hidden", recipeTab ? "xl:table-cell" : "lg:table-cell"), bar: "w-20" },
                  ...(recipeTab ? [] : [{ className: "hidden min-[1400px]:table-cell", bar: "w-24" }]),
                  { empty: true },
                ]}
              />
            )}
            {shown?.map((machine) =>
              isPhone(machine) ? (
                <PhoneRow key={machine.id} phone={machine} showRecipe={recipeTab} />
              ) : (
                <MachineRow
                  key={machine.id}
                  machine={machine}
                  letters={shown.some(isPhone) ? "mixed" : "small"}
                  me={me}
                  showRecipe={recipeTab}
                  running={
                    runningFailed
                      ? null
                      : running && (running.counts.get(machine.id) ?? (running.truncated ? null : idle))
                  }
                />
              ),
            )}
          </tbody>
        </ListTable>
        {isError && <LoadError what="machines" error={error} retry={() => refetch()} />}
        {list.data && <ListPager page={list.data.page} size={cursorPageSize} total={total} go={pages.go} />}
        {list.data && total === 0 && !filtered && (
          <NoMachinesInTab tab={tab} otherTotal={(recipeTab ? direct : recipe).data?.total ?? 0} />
        )}
        {list.data && total === 0 && filtered && (
          <p className="py-12 text-center text-sm text-muted-foreground">No machines match</p>
        )}
      </div>
    </section>
  )
}

/** The table in the static shell, which doesn't know `?tab=`: its HTML has every tab's form, and ShellTab keeps one. */
export function MachineTableShell() {
  const html = useShellHtml()
  return (
    <div>
      <div data-tab="direct">
        <MachineTable />
      </div>
      {html &&
        (["recipes", "services"] as const).map((tab) => (
          <div key={tab} data-tab={tab} hidden>
            <MachineQueryProvider initial={machineUrl(`tab=${tab}`)}>
              <MachineTable />
            </MachineQueryProvider>
          </div>
        ))}
      <ShellTab />
    </div>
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
    // The other tab only shows its count, read with the page.
    ...(!open && { refetchInterval: false as const, refetchOnWindowFocus: true }),
  })
}

const idle: RunningCounts = { terminals: 0, tunnels: 0 }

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
        <ListRow>
          <td>
            <div className="flex h-[1lh] min-w-0 items-center gap-2">
              <DeviceIcon type={machine.device_type} />
              <Link href={`/machines/${machine.id}`} className="min-w-0 font-medium after:absolute after:inset-0">
                <span className="block truncate-x trim-cap">{machine.alias}</span>
              </Link>
              <MachineDot machine={machine} letters={letters} />
              {subtitle && <span className="shrink-0 text-xs text-muted-foreground">{subtitle}</span>}
              {/* Above the row's link overlay, so a tag filters instead of opening the machine. */}
              <TagChips
                tags={machine.tags}
                className="relative z-10 hidden max-w-1/2 shrink-0 flex-nowrap overflow-hidden sm:inline-flex"
              />
            </div>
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
            <MachineNameAddress machine={machine} />
          </td>
          {!showRecipe && (
            <td className="hidden min-[1400px]:table-cell">
              <MachineIP machine={machine} />
            </td>
          )}
          <td className="hidden xl:table-cell">
            {machine.reach ? (
              <span className="block truncate text-muted-foreground">{reachLabel(machine.reach)}</span>
            ) : (
              <Running counts={running} />
            )}
          </td>
          <td className={cn("hidden whitespace-nowrap", showRecipe ? "xl:table-cell" : "lg:table-cell")}>
            {!machine.reach && (
              <span className="inline-flex items-center gap-1.5 font-mono text-code text-muted-foreground">
                {machineVersion(machine)}
                <MachineUpdate machine={machine} />
              </span>
            )}
          </td>
          {!showRecipe && (
            <td className="hidden truncate text-muted-foreground min-[1400px]:table-cell">
              {!machine.reach && `${formatPlatform(machine.platform)} ${machine.architecture}`}
            </td>
          )}
          <td className="text-right">{actions}</td>
        </ListRow>
      )}
    />
  )
}

const runningKinds = [
  { key: "terminals", short: "term", one: "terminal", many: "terminals" },
  { key: "tunnels", short: "tun", one: "tunnel", many: "tunnels" },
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

/** The selected tab, in the URL (?tab=; the Machines tab has no parameter); switching starts at page 1. */
function useTab(): [MachineTab, (tab: MachineTab) => void] {
  const { tab } = useMachineUrl()
  const select = (next: MachineTab) => {
    const address = new URL(window.location.href)
    if (next !== "direct") address.searchParams.set("tab", next)
    else address.searchParams.delete("tab")
    address.searchParams.delete("page")
    // A search or an open service belongs to its own kind of list: machines, or services.
    if ((next === "services") !== (tab === "services"))
      ["q", "service", "type"].forEach((key) => address.searchParams.delete(key))
    window.history.replaceState(null, "", address)
    openedUrl(address.href)
  }
  return [tab, select]
}
