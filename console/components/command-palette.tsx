"use client"

import {
  ArrowClockwiseIcon,
  BroadcastIcon,
  CaretRightIcon,
  CopyIcon,
  DeviceMobileIcon,
  GearSixIcon,
  GlobeIcon,
  KeyIcon,
  LaptopIcon,
  LockKeyIcon,
  PaperPlaneTiltIcon,
  PlugsIcon,
  PlusIcon,
  RecordIcon,
  ScrollIcon,
  ShareNetworkIcon,
  SignOutIcon,
  SignpostIcon,
  SwapIcon,
  TerminalWindowIcon,
  UserCircleIcon,
  UserIcon,
} from "@phosphor-icons/react"
import type { Icon } from "@phosphor-icons/react/lib"
import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query"
import dynamic from "next/dynamic"
import { useRouter } from "next/navigation"
import { useState } from "react"
import { setWorkspace } from "@/lib/workspace"
import { useDebounced } from "@/hooks/use-debounced"
import {
  loadedMachines,
  machineQuery,
  machineSearchQuery,
  meQuery,
  useApiQuery,
  usePhones,
  useWorkspace,
  workspacesQuery,
  type Machine,
} from "@/lib/api"
import { copyWithToast } from "@/lib/clipboard"
import { computerTitle, machineAddressRows, phoneTitle, serviceAddressRows } from "@/lib/machine-addresses"
import { useServerDomain } from "@/lib/machine-domains"
import { vaultUnlocked } from "@/lib/envvault/crypto"
import { readRecents } from "@/lib/recents"
import { matches, searchHref, searchQuery, type SearchItem, type SearchType } from "@/lib/search"
import { useFeatures } from "@/lib/features"
import { apiTokensPage, navigationGroups, served } from "@/lib/sections"
import { exitId, exitOffered, servicesQuery } from "@/lib/services"
import { settingsIndex } from "@/lib/settings-index"
import { useShellState } from "@/lib/use-shell-state"
import { useHelp } from "@/components/help-links"
import { openedUrl } from "@/components/list-toolbar"
import { MachineOptionLabel } from "@/components/machine-status"
import { SearchAside, SearchDialog, SearchList, SearchRow, searchRow } from "@/components/search-dialog"
import { StatusDot, WithDot } from "@/components/status-dot"
import type { PublishDraft } from "@/components/services/publish-dialog"
import { useSignOut } from "@/components/sign-out"
import { canHostTerminal, noTerminalReason, openNewTerminal } from "@/components/terminal/new-terminal"
import { orReload } from "@/lib/load-later"
import { Time } from "@/components/time"
import { Command, CommandGroup, CommandInput, CommandItem } from "@/components/command"

// The windows the actions open are loaded with the first use of one, not with every page. `ssr: false` gives each its own
// loading boundary: without one the whole page is hidden while it loads, and hiding resets it (ResetWhenHidden).
const AddMachineWindow = dynamic(
  orReload(() => import("@/components/add-machine-dialog").then((m) => m.AddMachineWindow)),
  {
    ssr: false,
  },
)
const NewTunnelDialog = dynamic(
  orReload(() => import("@/components/tunnels/new-tunnel").then((m) => m.NewTunnelDialog)),
  {
    ssr: false,
  },
)
const PublishDialog = dynamic(
  orReload(() => import("@/components/services/publish-dialog").then((m) => m.PublishDialog)),
  {
    ssr: false,
  },
)
const SendFilesDialog = dynamic(
  orReload(() => import("@/components/files/file-dialogs").then((m) => m.SendFilesDialog)),
  {
    ssr: false,
  },
)

/** What each type of result is called, in the order the groups are listed. */
const types: Record<SearchType, { title: string; icon: Icon }> = {
  machine: { title: "Machines", icon: LaptopIcon },
  terminal: { title: "Terminals", icon: TerminalWindowIcon },
  tunnel: { title: "Tunnels", icon: PlugsIcon },
  port_name: { title: "Services", icon: ShareNetworkIcon },
  domain: { title: "Domains", icon: GlobeIcon },
  recording: { title: "Recordings", icon: RecordIcon },
  recipe: { title: "Recipes", icon: ScrollIcon },
  api_token: { title: "API tokens", icon: LockKeyIcon },
  member: { title: "Members", icon: UserIcon },
}
const typeOrder = Object.keys(types) as SearchType[]
/** Results with something to copy. */
const copyable: SearchType[] = ["machine", "tunnel", "port_name"]
const widest = 50

const pages = [
  ...navigationGroups.flatMap((group) => group.items),
  apiTokensPage,
  { href: "/account" as const, title: "Account", icon: UserCircleIcon },
]

/** What the box asks for: anything, or the one thing an action still needs. */
type Mode = "all" | "terminal" | "scan" | "exit" | "copy" | "workspace"
const placeholders: Record<Mode, string> = {
  all: "Search or run a command",
  terminal: "New terminal on…",
  scan: "Scan the network of…",
  exit: "Exit node on…",
  copy: "Copy the address of…",
  workspace: "Switch to…",
}

/** Modes that ask for one machine. */
const machineModes: Mode[] = ["terminal", "scan", "exit"]

const exitHref = (machineId: string) => `/?tab=services&service=${exitId(machineId)}`

type Dialog = "machine" | "tunnel" | "send" | "publish"
/** Kept outside the open palette, so its text survives the page's shell being replaced while it is typed. */
type PaletteState = { open: boolean; mode: Mode; search: string }
const closed: PaletteState = { open: false, mode: "all", search: "" }
type Action = { id: string; title: string; words?: string; icon: Icon; mode?: Mode; run?: () => void }

/** ⌘K / Ctrl+K: open anything by name, or do something, from any page. */
export function CommandPalette() {
  const [state, setState] = useShellState("command-palette.tsx:state", closed)
  const setOpen = (open: boolean) => setState({ ...closed, open })
  const [dialog, setDialog] = useState<Dialog | null>(null)
  const [draft, setDraft] = useState<PublishDraft>()
  const { signOut, signOutForm } = useSignOut()
  const router = useRouter()

  const close = () => setDialog(null)
  const show = (href: string) => {
    close()
    router.push(href)
    if (window.location.pathname === "/") openedUrl(href)
  }
  return (
    <>
      <SearchDialog open={state.open} onOpenChange={setOpen} description="Open anything by name, or run a command">
        <Palette
          state={state}
          onChange={(next) => setState((current) => ({ ...current, ...next }))}
          onClose={() => setOpen(false)}
          onDialog={(next, about) => {
            setDraft(about)
            setDialog(next)
          }}
          onSignOut={signOut}
        />
      </SearchDialog>
      {dialog === "machine" && <AddMachineWindow open onOpenChange={close} />}
      {dialog === "tunnel" && <NewTunnelDialog onClose={close} />}
      {dialog === "publish" && (
        <PublishDialog
          draft={draft}
          onClose={close}
          onPublished={(service) => show(searchHref("port_name", service))}
          onOffered={(machineId) => show(exitHref(machineId))}
        />
      )}
      {dialog === "send" && <SendFilesDialog choose onClose={close} />}
      {signOutForm}
    </>
  )
}

/** The open palette: mounted per opening, so a closed one costs nothing. */
function Palette({
  state: { mode, search },
  onChange,
  onClose,
  onDialog,
  onSignOut,
}: {
  state: PaletteState
  onChange: (next: Partial<PaletteState>) => void
  onClose: () => void
  onDialog: (dialog: Dialog, draft?: PublishDraft) => void
  onSignOut: () => void
}) {
  // The type whose "More" was chosen: it alone is asked for, with as many as one search returns.
  const [wide, setWide] = useState<SearchType | null>(null)
  const typed = search.trim()
  const q = useDebounced(typed, 200)
  const client = useQueryClient()
  const router = useRouter()
  const workspace = useWorkspace()
  const ws = workspace?.id ?? ""
  const account = useApiQuery(meQuery).data?.id ?? ""
  const workspaces = useApiQuery(workspacesQuery).data ?? []

  const found = useQuery({
    ...(mode === "copy" ? searchQuery(ws, q, copyable, 10) : searchQuery(ws, q)),
    enabled: Boolean(ws) && (mode === "copy" || (mode === "all" && q !== "")),
  })
  const wider = useQuery({
    ...searchQuery(ws, q, wide ? [wide] : [], widest),
    enabled: Boolean(ws) && wide !== null,
    placeholderData: undefined,
  })
  const hosts = useQuery({ ...machineSearchQuery(ws, q), enabled: Boolean(ws) && machineModes.includes(mode) })

  const enter = (next: Mode) => {
    onChange({ mode: next, search: "" })
    setWide(null)
  }
  const go = (href: string) => {
    onClose()
    // A terminal has a tab of its own, as everywhere in the console.
    if (href.startsWith("/terminals/")) return void window.open(href, "_blank", "noopener")
    router.push(href)
    if (new URL(href, window.location.href).pathname === window.location.pathname) openedUrl(href)
  }
  // The name every machine has; another domain may not lead to all of them.
  const domain = useServerDomain()
  // A search result doesn't say that a machine is a phone, nor what addresses a service has: both are read here.
  const phones = new Set(usePhones(mode === "all" || mode === "copy").data?.map((phone) => phone.id))
  // In every search the Services rows read their addresses from the services list, as Copy an address does.
  const services = useQuery({
    ...servicesQuery(ws, undefined, q, 1),
    enabled: Boolean(ws) && (mode === "copy" || (mode === "all" && q !== "")),
  })
  const published = new Map(services.data?.items.map((service) => [service.id, service]))
  const wanted = new Set<string>()
  for (const group of [...(found.data?.groups ?? []), ...(wider.data?.groups ?? [])])
    if (group.type === "port_name") for (const item of group.items) wanted.add(item.id)
  const portMachines = [...published.values()].flatMap((service) =>
    service.kind === "port" && service.scope !== "all_machines" && service.machine_id && wanted.has(service.id)
      ? [service.machine_id]
      : [],
  )
  const machineIps = useQueries({
    queries: [...new Set(portMachines)].map(machineQuery),
    combine: (results) => new Map(results.map(({ data }) => [data?.id, data?.assigned_ip])),
  })
  const iconOf = (type: SearchType, id: string) =>
    type === "machine" && phones.has(id) ? DeviceMobileIcon : types[type].icon
  /** What "Copy the address of…" lists for one result: a row for each address it has. */
  const addresses = (type: SearchType, item: SearchItem): Copyable[] => {
    if (type !== "machine" && type !== "port_name") return item.address ? [item] : []
    const service = published.get(item.id)
    const rows =
      type === "machine"
        ? machineAddressRows(item.name, item.address, domain)
        : service
          ? serviceAddressRows(service, machineIps.get(service.machine_id))
          : []
    return rows.map((row) => ({ ...item, ...row, id: `${item.id}:${row.label}` }))
  }
  const copy = (item: Copyable) => {
    onClose()
    void copyWithToast(item.address ?? "", item.label ?? "Address")
  }
  const start = (next: Dialog, draft?: PublishDraft) => {
    onClose()
    onDialog(next, draft)
  }

  const help: Action[] = useHelp().map(({ href, page, ...entry }) => ({
    ...entry,
    run: () => {
      onClose()
      window.open(href, page ? "_blank" : "_self", "noopener")
    },
  }))
  const actions: Action[] = [
    { id: "terminal", title: "Open a terminal", words: "shell new ssh", icon: TerminalWindowIcon, mode: "terminal" },
    {
      id: "send",
      title: "Send files",
      words: "upload transfer app",
      icon: PaperPlaneTiltIcon,
      run: () => start("send"),
    },
    {
      id: "tunnel",
      title: "New tunnel",
      words: "create share port public url temporary tcp udp",
      icon: PlugsIcon,
      run: () => start("tunnel"),
    },
    {
      id: "publish",
      title: "New service",
      words: "publish port name app device host subnet lan network nas expose",
      icon: ShareNetworkIcon,
      run: () => start("publish"),
    },
    {
      id: "scan",
      title: "Scan a machine’s network",
      words: "lan subnet discover hosts find wake",
      icon: BroadcastIcon,
      mode: "scan",
    },
    { id: "exit", title: "Exit node", words: "offer proxy browse vpn", icon: SignpostIcon, mode: "exit" },
    { id: "machine", title: "Add machine", words: "new install connect", icon: PlusIcon, run: () => start("machine") },
    { id: "copy", title: "Copy an address or link", words: "ip url", icon: CopyIcon, mode: "copy" },
    ...(workspaces.length > 1
      ? [
          {
            id: "workspace",
            title: "Switch workspace",
            words: "team personal",
            icon: SwapIcon,
            mode: "workspace",
          } as const,
        ]
      : []),
    ...help,
    {
      id: "sign-out",
      title: "Sign out",
      words: "log out logout",
      icon: SignOutIcon,
      run: () => {
        onClose()
        onSignOut()
      },
    },
  ]

  // Everything below is already in this browser, so it answers before the search does.
  const has = (text: string) => matches(text, typed)
  const features = useFeatures()
  const team = workspace?.kind === "team"
  const recents = readRecents(account, ws).filter(
    (item) => Object.hasOwn(types, item.type) && (!typed || has(`${item.name} ${item.detail ?? ""}`)),
  )
  const shownActions = actions.filter((action) => !typed || has(`${action.title} ${action.words ?? ""}`))
  const shownPages = pages.filter((page) => served(page, features) && (!typed || has(page.title)))
  const shownSettings = typed
    ? settingsIndex
        .filter(
          (entry) =>
            served(entry, features) &&
            (!entry.team || team) &&
            has(`${entry.title} ${entry.page} ${entry.words ?? ""}`),
        )
        .sort((a, b) => Number(has(b.title)) - Number(has(a.title)))
        .slice(0, 6)
    : []
  const shownWorkspaces = workspaces.filter(
    (entry) => entry.id !== ws && (mode === "workspace" ? !typed || has(entry.name) : typed && has(entry.name)),
  )
  const variables = typed
    ? loadedVariables(client.getQueriesData<string[]>({ queryKey: ["env-names"] }), ws)
        .filter((entry) => has(entry.name))
        .slice(0, 5)
    : []

  const answered = q === typed && found.isSuccess && !found.isPlaceholderData
  /** One type's rows: the server's answer, or until it is here what this browser has that matches the text. */
  const rowsOf = (type: SearchType) => {
    const group = found.data?.groups.find((entry) => entry.type === type)
    const all = wide === type ? wider.data?.groups[0] : undefined
    const items = (all ?? group)?.items ?? []
    if (answered) return { items, more: !all && Boolean(group?.more) }
    const earlier = items.filter((item) => has(itemText(item)))
    const loaded =
      type === "machine" && typed ? loadedMachines(client, ws).filter((machine) => has(machineText(machine))) : []
    const seen = new Set(earlier.map((item) => item.id))
    return {
      items: [
        ...loaded
          .filter((m) => !seen.has(m.id))
          .slice(0, 5)
          .map(machineItem),
        ...earlier,
      ],
      more: false,
    }
  }
  const searching = machineModes.includes(mode)
    ? hosts.isFetching
    : typed !== q || found.isFetching || wider.isFetching || services.isLoading
  const searchable = mode === "copy" || (mode === "all" && typed !== "")
  const groups = searchable
    ? (mode === "copy" ? copyable : typeOrder)
        .map((type) => ({ type, ...rowsOf(type) }))
        .map((group) =>
          mode === "copy" ? { ...group, items: group.items.flatMap((item) => addresses(group.type, item)) } : group,
        )
        .filter((group) => group.items.length > 0)
    : []
  const failed = searchable ? (found.data?.failed ?? []) : []
  const machineGroup = groups.filter((group) => group.type === "machine")
  const otherGroups = groups.filter((group) => group.type !== "machine")

  /** A machine's or service's addresses on one line, or undefined for the detail the search answer carries. */
  const addressAside = (type: SearchType, item: Copyable) => {
    if (mode !== "all" || (type !== "machine" && type !== "port_name")) return undefined
    const service = type === "port_name" ? published.get(item.id) : undefined
    const rows =
      type === "machine"
        ? machineAddressRows(item.name, item.address, domain)
        : service
          ? serviceAddressRows(service, machineIps.get(service.machine_id))
          : []
    if (!rows.length) return undefined
    return (
      <span className="ml-auto flex max-w-[78%] min-w-0 shrink-0 items-center gap-2 text-xs font-normal text-muted-foreground">
        {rows.map((row, at) => (
          <span
            key={row.label}
            title={row.label === "Computer IP" ? computerTitle : row.label === "App IP" ? phoneTitle : row.address}
            className={
              at === 0
                ? "min-w-0 truncate"
                : at === 1
                  ? "hidden shrink-0 min-[420px]:inline"
                  : "hidden shrink-0 min-[560px]:inline"
            }
          >
            {row.address}
          </span>
        ))}
      </span>
    )
  }

  const resultGroup = ({ type, items, more }: { type: SearchType; items: Copyable[]; more: boolean }) => (
    // Temporary tunnels go on under the tunnels' heading.
    <CommandGroup key={type} heading={types[type].title}>
      {items.map((item) => (
        <SearchRow
          key={item.id}
          value={`${type}:${item.id}`}
          icon={iconOf(type, item.id)}
          onSelect={() => (mode === "copy" ? copy(item) : go(searchHref(type, item)))}
        >
          <Label
            name={item.name}
            online={item.online}
            capitals={type === "machine" && items.some((each) => phones.has(each.id))}
          />
          {addressAside(type, item) ?? (
            <SearchAside>
              {mode === "copy" || type === "machine" ? (
                item.label ? (
                  `${item.label} ${item.address}`
                ) : (
                  item.address
                )
              ) : item.at ? (
                <>
                  {item.detail === "exec" ? "Command" : "Terminal"} · <Time iso={item.at} relative />
                </>
              ) : (
                item.detail
              )}
            </SearchAside>
          )}
        </SearchRow>
      ))}
      {more && (
        <SearchRow value={`more:${type}`} icon={CaretRightIcon} onSelect={() => setWide(type)}>
          <span className="text-muted-foreground">
            {wide === type && wider.isFetching ? "Loading…" : `More ${types[type].title.toLowerCase()}`}
          </span>
        </SearchRow>
      )}
    </CommandGroup>
  )

  // Only about all machines: neither a search nor the first page of many says that none is ready.
  const allHosts = !search.trim() && hosts.data?.items.length === hosts.data?.total ? hosts.data?.items : undefined
  const noTerminal = mode === "terminal" ? noTerminalReason(allHosts) : undefined

  return (
    <Command shouldFilter={false} loop label="Search">
      <CommandInput
        // Its own field per mode, so the text and the highlighted row start over.
        key={mode}
        autoFocus
        placeholder={placeholders[mode]}
        value={search}
        onValueChange={(next) => {
          onChange({ search: next })
          setWide(null)
        }}
        onKeyDown={(event) => {
          if (mode === "all" || search !== "" || (event.key !== "Backspace" && event.key !== "Escape")) return
          // Back to everything; Escape there closes.
          event.preventDefault()
          event.stopPropagation()
          enter("all")
        }}
      />
      <SearchList
        searching={searching}
        empty={hosts.isError ? "Couldn’t search. Check your connection and try again." : noTerminal}
      >
        {noTerminal && hosts.data!.items.length > 0 && (
          <p className="px-3 pt-2.5 pb-1 text-sm text-muted-foreground">{noTerminal}</p>
        )}
        {machineModes.includes(mode) && hosts.data && hosts.data.items.length > 0 && (
          <CommandGroup heading="Machines">
            {hosts.data.items.map((machine) => (
              <CommandItem
                key={machine.id}
                value={machine.id}
                className={searchRow}
                disabled={mode === "terminal" && !canHostTerminal(machine)}
                onSelect={() => {
                  if (mode === "scan") return start("publish", { machineId: machine.id, kind: "host", scan: true })
                  if (mode === "exit")
                    return exitOffered(machine, ws || "personal")
                      ? go(exitHref(machine.id))
                      : start("publish", { machineId: machine.id, kind: "exit" })
                  onClose()
                  openNewTerminal(machine, ws || "personal")
                }}
              >
                <MachineOptionLabel machine={machine} />
              </CommandItem>
            ))}
          </CommandGroup>
        )}

        {mode === "workspace" && shownWorkspaces.length > 0 && (
          <CommandGroup>{shownWorkspaces.map(workspaceRow)}</CommandGroup>
        )}

        {mode === "copy" && groups.map(resultGroup)}

        {mode === "all" && (
          <>
            {!typed && recents.length > 0 && (
              <CommandGroup heading="Recent">
                {recents.slice(0, 5).map((item) => (
                  <SearchRow
                    key={item.href}
                    value={`recent:${item.href}`}
                    icon={iconOf(item.type, item.id)}
                    onSelect={() => go(item.href)}
                  >
                    <Label name={item.name} />
                    <SearchAside>{item.detail}</SearchAside>
                  </SearchRow>
                ))}
              </CommandGroup>
            )}
            {machineGroup.map(resultGroup)}
            {shownPages.length > 0 && typed && <CommandGroup heading="Pages">{shownPages.map(pageRow)}</CommandGroup>}
            {shownActions.length > 0 && (
              <CommandGroup heading="Actions">
                {shownActions.map((action) => (
                  <SearchRow
                    key={action.id}
                    value={`action:${action.id}`}
                    icon={action.icon}
                    onSelect={() => (action.mode ? enter(action.mode) : action.run?.())}
                  >
                    {action.title}
                    {action.mode && action.mode !== "scan" && "…"}
                  </SearchRow>
                ))}
              </CommandGroup>
            )}
            {shownSettings.length > 0 && (
              <CommandGroup heading="Settings">
                {shownSettings.map((entry) => (
                  <SearchRow
                    key={entry.href + entry.title}
                    value={`setting:${entry.href}:${entry.title}`}
                    icon={GearSixIcon}
                    onSelect={() => go(entry.href)}
                  >
                    <Label name={entry.title} />
                    <SearchAside>{entry.page}</SearchAside>
                  </SearchRow>
                ))}
              </CommandGroup>
            )}
            {typed && shownWorkspaces.length > 0 && (
              <CommandGroup heading="Workspaces">{shownWorkspaces.map(workspaceRow)}</CommandGroup>
            )}
            {otherGroups.map(resultGroup)}
            {variables.length > 0 && (
              <CommandGroup heading="Environment variables">
                {variables.map((entry) => (
                  <SearchRow
                    key={entry.href + entry.name}
                    value={`variable:${entry.href}:${entry.name}`}
                    icon={KeyIcon}
                    onSelect={() => go(entry.href)}
                  >
                    <Label name={entry.name} />
                  </SearchRow>
                ))}
              </CommandGroup>
            )}
            {!typed && <CommandGroup heading="Pages">{shownPages.map(pageRow)}</CommandGroup>}
          </>
        )}
        {(failed.length > 0 || (searchable && (found.isError || (mode === "copy" && services.isError)))) &&
          !searching && (
            <CommandGroup>
              <SearchRow
                value="retry"
                icon={ArrowClockwiseIcon}
                onSelect={() => {
                  if (services.isError) void services.refetch()
                  void found.refetch()
                }}
              >
                <span className="text-muted-foreground">
                  {found.isError || services.isError
                    ? "Couldn’t search. Try again"
                    : `Couldn’t search ${failed.map((type) => types[type].title.toLowerCase()).join(", ")}. Try again`}
                </span>
              </SearchRow>
            </CommandGroup>
          )}
      </SearchList>
    </Command>
  )

  function workspaceRow({ id, name }: { id: string; name: string }) {
    return (
      <SearchRow
        key={id}
        value={`workspace:${id}`}
        icon={SwapIcon}
        onSelect={() => {
          onClose()
          setWorkspace(id)
        }}
      >
        <Label name={name} />
      </SearchRow>
    )
  }
  function pageRow({ href, title, icon }: { href: string; title: string; icon: Icon }) {
    return (
      <SearchRow key={href} value={`page:${href}`} icon={icon} onSelect={() => go(href)}>
        {title}
      </SearchRow>
    )
  }
}

function Label({ name, online, capitals }: { name: string; online?: boolean; capitals?: boolean }) {
  return (
    <span className="flex min-w-0 flex-1" title={name}>
      <WithDot capitals={capitals} dot={online !== undefined && <StatusDot online={online} />}>
        <span className="truncate-x trim-cap">{name}</span>
      </WithDot>
    </span>
  )
}

const machineText = (machine: Machine) => `${machine.alias} ${machine.assigned_ip ?? ""}`
const machineItem = (machine: Machine): SearchItem => ({
  id: machine.id,
  name: machine.alias,
  address: machine.assigned_ip,
  online: machine.online,
})
/** A search row, or one of a machine's or service's addresses to copy, named. */
type Copyable = SearchItem & { label?: string }

const itemText = (item: SearchItem) => `${item.name} ${item.detail ?? ""} ${item.address ?? ""}`

/**
 * The names of environment variables this browser has read in this workspace since the vault was unlocked: nothing is
 * fetched or unlocked for search, and a locked vault offers none.
 */
function loadedVariables(lists: [readonly unknown[], string[] | undefined][], workspace: string) {
  if (!vaultUnlocked()) return []
  return lists.flatMap(([key, names]) => {
    const scope = key[1]
    const machine =
      typeof scope === "object" && scope !== null ? (scope as { workspace?: string; machine?: string }) : null
    if (machine ? machine.workspace !== workspace : key[2] !== workspace) return []
    const href = machine?.machine ? `/environment?machine=${encodeURIComponent(machine.machine)}` : "/environment"
    return (names ?? []).map((name) => ({ name, href }))
  })
}
