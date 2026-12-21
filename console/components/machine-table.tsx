"use client"

import { DeviceIcon } from "@/components/device-icon"
import { InfoIcon, LaptopIcon, MagnifyingGlassIcon, XIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useDeferredValue, useState } from "react"
import { cn } from "@/lib/utils"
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
import { formatCount } from "@/lib/billing"
import { formatPlatform } from "@/lib/format"
import { cursorPageSize } from "@/lib/cursor-pages"
import { parseQuery, type FilterKey, type Filters } from "@/lib/machine-filter"
import { machineListQuery, type MachineSource } from "@/lib/machine-list"
import { appListQuery } from "@/lib/app-list"
import { shownTabs } from "@/lib/machine-tab"
import { tagsLive, tagsQuery } from "@/lib/policy"
import { useLastCount } from "@/lib/last-count"
import { useWorkspaceId } from "@/lib/workspace"
import { ListPager } from "@/components/list-pager"
import { TagChips } from "@/components/machine-tags"
import { AddMachineDialog } from "@/components/add-machine-dialog"
import { AppsTable } from "@/components/app-rows"
import { MachineRowMenus } from "@/components/machine-actions"
import { useMachineQuery, useMachineUrl, type MachineTab } from "@/components/machine-query"
import { MachineAddressStack } from "@/components/machine-address"
import { FilterButton, FilterChip } from "@/components/machine-filters"
import { MachineUpdate } from "@/components/machine-update"
import { MachineDot, machineVersion } from "@/components/machine-status"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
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
  const [selected, setTab] = useTab()
  // Apps belong to the account, so a team workspace has no Apps tab.
  const appsHere = workspace?.kind !== "team"
  const tab = selected === "apps" && !appsHere ? "direct" : selected
  const pages = usePages(query, tab)
  // Every tab is listed with the same search (machines also with the filters): the other tabs' first pages give their counts.
  const filters = Object.fromEntries(applied)
  const direct = useMachineList(workspace?.id, parsed.text, filters, tab === "direct" ? pages.page : 1, "direct")
  const recipe = useMachineList(workspace?.id, parsed.text, filters, tab === "recipes" ? pages.page : 1, "recipe")
  const apps = useAppList(workspace?.id, parsed.text, tab === "apps" ? pages.page : 1, appsHere, tab === "apps")
  const machines = tab === "recipes" ? recipe : direct
  const list = tab === "apps" ? apps : machines
  const recipeTab = tab === "recipes"
  const appsTab = tab === "apps"
  const titles = { direct: "Machines", recipes: "Recipe machines", apps: "Apps" }
  const totals = { direct: direct.data?.total, recipes: recipe.data?.total, apps: apps.data?.total }
  const tabs = shownTabs(
    tab,
    filtered,
    Boolean(parsed.text),
    { total: totals.recipes, isError: recipe.isError },
    appsHere ? { total: totals.apps, isError: apps.isError } : undefined,
  ).map((id) => ({ id, title: titles[id], count: totals[id] }))
  const showTabs = tabs.length > 1
  const { isPending, isError, error, refetch } = list
  // The cards' count (already loaded with them) sizes the loading rows.
  const summary = useApiQuery({ ...machineSummaryQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
  const shown = machines.data?.items
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(`machines:${workspaceId}:${tab}:${query}:${pages.page}`, (appsTab ? apps.data?.items : shown)?.length)
  const total = list.data?.total ?? 0

  return (
    <section id="machines-table" className="flex scroll-mt-16 flex-col gap-3">
      <div className="flex items-center gap-2">
        <InputGroup className="h-8 max-w-sm border-transparent bg-surface dark:bg-surface">
          {/* Same type and icon size as the header's search, so the two read as one control. */}
          <InputGroupAddon>
            <MagnifyingGlassIcon className="size-4" />
          </InputGroupAddon>
          <InputGroupInput
            className="md:text-sm"
            placeholder={appsTab ? "Search apps" : "Search machines"}
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            spellCheck={false}
          />
          {query && (
            <InputGroupAddon align="inline-end">
              <button
                type="button"
                aria-label="Clear search"
                onClick={() => setQuery("")}
                className="text-muted-foreground outline-none hover:text-foreground"
              >
                <XIcon className="size-3.5" />
              </button>
            </InputGroupAddon>
          )}
        </InputGroup>
        {/* Apps are searched by name only: the filters are machine filters. */}
        {!appsTab && <FilterButton query={query} keys={keys} filters={parsed.filters} onQuery={setQuery} tags={tags} />}
        <div className="ml-auto">
          <AddMachineDialog />
        </div>
      </div>
      {filtered && !appsTab && list.data && (
        <div className="flex flex-wrap items-center gap-2">
          {applied.map(([key, value]) => (
            <FilterChip key={key} name={key} value={value} query={query} onQuery={setQuery} tags={tags} />
          ))}
          <span className="px-1 text-xs text-muted-foreground">
            {total} {total === 1 ? "machine" : "machines"}
          </span>
        </div>
      )}

      {showTabs && (
        <nav className="-mb-px no-scrollbar flex gap-1 overflow-x-auto border-b border-divider" role="tablist">
          {tabs.map(({ id, title, count }, index) => (
            <button
              key={id}
              id={`machines-tab-${id}`}
              type="button"
              role="tab"
              aria-controls={`machines-panel-${id}`}
              data-machine-tab={id}
              data-count={count}
              aria-selected={tab === id}
              tabIndex={tab === id ? 0 : -1}
              onClick={() => setTab(id)}
              onKeyDown={(event) => {
                const step = tabStep(event.key, index, tabs.length)
                if (step === undefined) return
                event.preventDefault()
                setTab(tabs[step].id)
                document.getElementById(`machines-tab-${tabs[step].id}`)?.focus()
              }}
              className={cn(
                "shrink-0 border-b-2 border-transparent px-2.5 pb-2.5 text-sm text-muted-foreground transition-colors hover:text-foreground",
                tab === id && "border-foreground text-foreground",
              )}
            >
              {title}
              {count !== undefined && <span className="ml-1.5 tabular-nums text-muted-foreground">{formatCount(count)}</span>}
            </button>
          ))}
        </nav>
      )}

      <div
        id={`machines-panel-${tab}`}
        role={showTabs ? "tabpanel" : undefined}
        aria-labelledby={showTabs ? `machines-tab-${tab}` : undefined}
        tabIndex={showTabs ? 0 : undefined}
      >
        {appsTab && <AppsTable apps={apps.data?.items} pending={apps.isPending} rows={lastRows ?? 3} />}
        {/* Fixed column widths: loading data (or a long name) never moves the columns. */}
        {!appsTab && (
          <table className="w-full table-fixed text-sm">
            <colgroup>
              <col />
              {recipeTab && <col className="hidden w-[16%] md:table-column" />}
              <col className="hidden w-[32%] md:table-column lg:w-[28%]" />
              <col className="hidden w-[20%] lg:table-column" />
              <col className="hidden w-[15%] lg:table-column" />
              <col className="w-12" />
            </colgroup>
            <thead className="border-b border-divider text-left text-xs text-muted-foreground">
              <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
                <th>Machine</th>
                {recipeTab && <th className="hidden md:table-cell">Recipe</th>}
                <th className="hidden md:table-cell">
                  <span className="inline-flex items-center gap-1">
                    <span className="trim-cap">Address</span>
                    <Tooltip>
                      <TooltipTrigger
                        render={
                          <span
                            className="inline-flex text-muted-foreground hover:text-foreground"
                            aria-label="About addresses"
                          />
                        }
                      >
                        <InfoIcon className="size-3.5" />
                      </TooltipTrigger>
                      <TooltipContent className="max-w-64">
                        Open it from any of your machines with Paperboat, by name or IP.
                      </TooltipContent>
                    </Tooltip>
                  </span>
                </th>
                <th className="hidden lg:table-cell">Running</th>
                <th className="hidden lg:table-cell">Version</th>
                <th className="w-12" aria-label="Actions" />
              </tr>
            </thead>
            <tbody className="divide-y divide-divider">
              {isPending && (
                <TableRowsSkeleton
                  rows={lastRows ?? Math.min(summary.data?.total ?? 12, cursorPageSize)}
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
                  me={me}
                  showRecipe={recipeTab}
                  running={runningFailed ? null : running && (running.counts.get(machine.id) ?? (running.truncated ? null : idle))}
                />
              ))}
            </tbody>
          </table>
        )}
        {isError && <LoadError what={appsTab ? "apps" : "machines"} error={error} retry={() => refetch()} />}
        {list.data && <ListPager page={list.data.page} size={cursorPageSize} total={total} go={pages.go} />}
        {appsTab && list.data && total === 0 && (
          <p className="py-12 text-center text-sm text-muted-foreground">
            {parsed.text ? "No apps match this search" : "Apps you sign in on a phone or TV appear here"}
          </p>
        )}
        {!appsTab && list.data && total === 0 && !filtered && (
          <NoMachinesInTab tab={tab} otherTotal={(recipeTab ? direct : recipe).data?.total ?? 0} />
        )}
        {!appsTab && list.data && total === 0 && filtered && (
          <p className="py-12 text-center text-sm text-muted-foreground">
            No machines match these filters
          </p>
        )}
      </div>
    </section>
  )
}

function useMachineList(workspace: string | undefined, text: string, filters: Filters, page: number, source: MachineSource) {
  return useApiQuery({ ...machineListQuery(workspace ?? "", text, filters, page, source), enabled: Boolean(workspace) })
}

function useAppList(workspace: string | undefined, text: string, page: number, enabled: boolean, poll: boolean) {
  return useApiQuery({ ...appListQuery(workspace ?? "", text, page, poll), enabled: enabled && Boolean(workspace) })
}

const idle: RunningCounts = { terminals: 0, tunnels: 0, previews: 0 }

/** The tab an arrow, Home or End key moves to (wrapping at the ends), or undefined for other keys. */
function tabStep(key: string, index: number, count: number): number | undefined {
  if (key === "ArrowLeft") return (index + count - 1) % count
  if (key === "ArrowRight") return (index + 1) % count
  if (key === "Home") return 0
  if (key === "End") return count - 1
  return undefined
}

function MachineRow({
  machine,
  me,
  showRecipe,
  running,
}: {
  machine: Machine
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
              <Link
                href={`/machines/${machine.id}`}
                className="min-w-0 font-medium after:absolute after:inset-0"
              >
                <span className="block truncate-x trim-cap">{machine.alias}</span>
              </Link>
              <MachineDot machine={machine} />
              {/* Above the row's link overlay, so a tag filters instead of opening the machine. */}
              <TagChips tags={machine.tags} className="relative z-10 hidden min-w-0 sm:inline-flex" />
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
            <Running counts={running} />
          </td>
          <td className="hidden whitespace-nowrap lg:table-cell">
            <span className="inline-flex items-center gap-1.5 font-mono text-code text-muted-foreground">
              {machineVersion(machine)}
              <MachineUpdate machine={machine} />
            </span>
            <div className="text-xs text-muted-foreground">
              {formatPlatform(machine.platform)}{" "}
              <span className="text-muted-foreground/70">{machine.architecture}</span>
            </div>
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
  const text = tab === "direct" ? "All your machines were added through recipes" : "No machines were added through a recipe"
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

/** The selected tab, in the URL (?tab=recipes or ?tab=apps; the Machines tab has no parameter); switching starts at page 1. */
function useTab(): [MachineTab, (tab: MachineTab) => void] {
  const url = useMachineUrl()
  const [chosen, setChosen] = useState<{ tab: MachineTab; url: typeof url } | null>(null)
  const tab = chosen?.url === url ? chosen.tab : url.tab
  const select = (next: MachineTab) => {
    setChosen({ tab: next, url })
    const address = new URL(window.location.href)
    if (next !== "direct") address.searchParams.set("tab", next)
    else address.searchParams.delete("tab")
    address.searchParams.delete("page")
    window.history.replaceState(null, "", address)
  }
  return [tab, select]
}
