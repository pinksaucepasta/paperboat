"use client"

import {
  ArrowClockwiseIcon,
  BroadcastIcon,
  CaretRightIcon,
  CircleNotchIcon,
  CopyIcon,
  EyeIcon,
  GearSixIcon,
  GlobeIcon,
  KeyIcon,
  LaptopIcon,
  LockKeyIcon,
  MagnifyingGlassIcon,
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
import { useQuery, useQueryClient } from "@tanstack/react-query"
import dynamic from "next/dynamic"
import { useRouter } from "next/navigation"
import { useEffect, useState, useSyncExternalStore } from "react"
import { toast } from "sonner"
import { setWorkspace } from "@/lib/workspace"
import { useDebounced } from "@/hooks/use-debounced"
import {
  loadedMachines,
  machineSearchQuery,
  meQuery,
  useApiQuery,
  useWorkspace,
  workspacesQuery,
  type Machine,
} from "@/lib/api"
import { copyText } from "@/lib/clipboard"
import { vaultUnlocked } from "@/lib/envvault/crypto"
import { readRecents } from "@/lib/recents"
import { matches, searchHref, searchQuery, type SearchItem, type SearchType } from "@/lib/search"
import { apiTokensPage, navigationGroups, sections } from "@/lib/sections"
import { exitId } from "@/lib/services"
import { settingsIndex } from "@/lib/settings-index"
import { useShellState } from "@/lib/use-shell-state"
import { useHelp } from "@/components/help-links"
import { openedUrl } from "@/components/list-toolbar"
import { MachineOptionLabel, StatusDot } from "@/components/machine-status"
import type { PublishDraft } from "@/components/services/publish-dialog"
import { useSignOut } from "@/components/sign-out"
import { canHostTerminal, openNewTerminal } from "@/components/terminal/new-terminal"
import { Time } from "@/components/time"
import {
  Command,
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Kbd } from "@/components/ui/kbd"

// The windows the actions open are loaded with the first use of one, not with every page. `ssr: false` gives each its own
// loading boundary: without one the whole page is hidden while it loads, and hiding resets it (ResetWhenHidden).
const AddMachineWindow = dynamic(() => import("@/components/add-machine-dialog").then((m) => m.AddMachineWindow), {
  ssr: false,
})
const NewPreviewDialog = dynamic(() => import("@/components/tunnels/new-preview").then((m) => m.NewPreviewDialog), {
  ssr: false,
})
const NewTunnelDialog = dynamic(() => import("@/components/tunnels/new-tunnel").then((m) => m.NewTunnelDialog), {
  ssr: false,
})
const PublishDialog = dynamic(() => import("@/components/services/publish-dialog").then((m) => m.PublishDialog), {
  ssr: false,
})
const SendFilesDialog = dynamic(() => import("@/components/files/file-dialogs").then((m) => m.SendFilesDialog), {
  ssr: false,
})

/** The shortcut as this computer's keyboard names it; the server cannot know, so ⌘K until hydrated. */
const useShortcut = () =>
  useSyncExternalStore(
    () => () => {},
    () => (/Mac|iPhone|iPad/.test(navigator.platform) ? "⌘K" : "Ctrl K"),
    () => "⌘K",
  )

/** What each type of result is called, in the order the groups are listed. */
const types: Record<SearchType, { title: string; icon: Icon }> = {
  machine: { title: "Machines", icon: LaptopIcon },
  terminal: { title: "Terminals", icon: TerminalWindowIcon },
  preview: { title: "Previews", icon: EyeIcon },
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
const copyable: SearchType[] = ["machine", "preview", "tunnel", "port_name"]
const widest = 50

const pages = [
  // Previews is a tab of Tunnels, found by its own name too.
  ...navigationGroups
    .flatMap((group) => group.items)
    .flatMap((page) => (page === sections.tunnels ? [page, sections.previews] : [page])),
  apiTokensPage,
  { href: "/account" as const, title: "Account", icon: UserCircleIcon },
]

/** What the box asks for: anything, or the one thing an action still needs. */
type Mode = "all" | "terminal" | "scan" | "exit" | "copy" | "workspace"
const placeholders: Record<Mode, string> = {
  all: "Search or run a command",
  terminal: "Open a terminal on…",
  scan: "Scan the network of…",
  exit: "Exit node on…",
  copy: "Copy the address of…",
  workspace: "Switch to…",
}

/** Modes that ask for one machine. */
const machineModes: Mode[] = ["terminal", "scan", "exit"]

const exitHref = (machineId: string) => `/?tab=services&service=${exitId(machineId)}`

type Dialog = "machine" | "preview" | "tunnel" | "send" | "publish"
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
  const shortcut = useShortcut()
  const router = useRouter()

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key.toLowerCase() === "k" && (event.metaKey || event.ctrlKey)) {
        event.preventDefault()
        setState((current) => ({ ...closed, open: !current.open }))
      }
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [setState])

  const close = () => setDialog(null)
  const show = (href: string) => {
    close()
    router.push(href)
    if (window.location.pathname === "/") openedUrl(href)
  }
  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        className="flex h-8 items-center gap-2 rounded-md px-2 text-sm text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 lg:w-60 lg:bg-surface lg:px-2.5"
        aria-label="Search"
      >
        <MagnifyingGlassIcon className="size-4" />
        <span className="hidden flex-1 text-left lg:inline">Search</span>
        <Kbd className="hidden lg:inline-flex">{shortcut}</Kbd>
      </button>
      <CommandDialog
        open={state.open}
        onOpenChange={setOpen}
        title="Search"
        description="Open anything by name, or run a command"
        className="top-2 sm:top-[12vh] sm:max-w-xl"
      >
        {state.open && (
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
        )}
      </CommandDialog>
      {dialog === "machine" && <AddMachineWindow open onOpenChange={close} />}
      {dialog === "preview" && <NewPreviewDialog onClose={close} />}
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
  const copy = (item: SearchItem) => {
    onClose()
    void copyText(item.address ?? "").then((done) =>
      done ? toast.success(`Copied ${item.address}`) : toast.error("Couldn’t copy", { description: item.address }),
    )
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
      words: "upload transfer phone",
      icon: PaperPlaneTiltIcon,
      run: () => start("send"),
    },
    { id: "preview", title: "New preview", words: "create share port", icon: EyeIcon, run: () => start("preview") },
    { id: "tunnel", title: "New tunnel", words: "create public url", icon: PlugsIcon, run: () => start("tunnel") },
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
  const team = workspace?.kind === "team"
  const recents = readRecents(account, ws).filter((item) => Object.hasOwn(types, item.type) && (!typed || has(`${item.name} ${item.detail ?? ""}`)))
  const shownActions = actions.filter((action) => !typed || has(`${action.title} ${action.words ?? ""}`))
  const shownPages = pages.filter((page) => !typed || has(page.title))
  const shownSettings = typed
    ? settingsIndex
        .filter((entry) => (!entry.team || team) && has(`${entry.title} ${entry.page} ${entry.words ?? ""}`))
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
  const searching = machineModes.includes(mode) ? hosts.isFetching : typed !== q || found.isFetching || wider.isFetching
  const searchable = mode === "copy" || (mode === "all" && typed !== "")
  const groups = searchable
    ? (mode === "copy" ? copyable : typeOrder)
        .map((type) => ({ type, ...rowsOf(type) }))
        .map((group) => (mode === "copy" ? { ...group, items: group.items.filter((item) => item.address) } : group))
        .filter((group) => group.items.length > 0)
    : []
  const failed = searchable ? (found.data?.failed ?? []) : []
  const machineGroup = groups.filter((group) => group.type === "machine")
  const otherGroups = groups.filter((group) => group.type !== "machine")

  const resultGroup = ({ type, items, more }: { type: SearchType; items: SearchItem[]; more: boolean }) => (
    <CommandGroup key={type} heading={types[type].title}>
      {items.map((item) => (
        <Row
          key={item.id}
          value={`${type}:${item.id}`}
          icon={types[type].icon}
          onSelect={() => (mode === "copy" ? copy(item) : go(searchHref(type, item)))}
        >
          <Label name={item.name} online={item.online} />
          <Aside>
            {mode === "copy" || type === "machine" ? (
              item.address
            ) : item.at ? (
              <>
                {item.detail === "exec" ? "Command" : "Terminal"} · <Time iso={item.at} relative />
              </>
            ) : (
              item.detail
            )}
          </Aside>
        </Row>
      ))}
      {more && (
        <Row value={`more:${type}`} icon={CaretRightIcon} onSelect={() => setWide(type)}>
          <span className="text-muted-foreground">
            {wide === type && wider.isFetching ? "Loading…" : `More ${types[type].title.toLowerCase()}`}
          </span>
        </Row>
      )}
    </CommandGroup>
  )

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
      <CommandList className="max-h-[60dvh] sm:max-h-96" data-searching={searching || undefined}>
        <CommandEmpty>
          {searching ? (
            <span className="inline-flex items-center gap-2">
              <CircleNotchIcon className="size-3.5 animate-spin" /> Searching…
            </span>
          ) : hosts.isError ? (
            "Couldn’t search. Check your connection and try again."
          ) : (
            "Nothing found"
          )}
        </CommandEmpty>

        {machineModes.includes(mode) && hosts.data && hosts.data.items.length > 0 && (
          <CommandGroup heading="Machines">
            {hosts.data.items.map((machine) => (
              <CommandItem
                key={machine.id}
                value={machine.id}
                className={row}
                disabled={mode === "terminal" && !canHostTerminal(machine)}
                onSelect={() => {
                  if (mode === "scan") return start("publish", { machineId: machine.id, kind: "host" })
                  if (mode === "exit")
                    return machine.exit_node_offered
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
                  <Row
                    key={item.href}
                    value={`recent:${item.href}`}
                    icon={types[item.type].icon}
                    onSelect={() => go(item.href)}
                  >
                    <Label name={item.name} />
                    <Aside>{item.detail}</Aside>
                  </Row>
                ))}
              </CommandGroup>
            )}
            {machineGroup.map(resultGroup)}
            {shownPages.length > 0 && typed && <CommandGroup heading="Pages">{shownPages.map(pageRow)}</CommandGroup>}
            {shownActions.length > 0 && (
              <CommandGroup heading="Actions">
                {shownActions.map((action) => (
                  <Row
                    key={action.id}
                    value={`action:${action.id}`}
                    icon={action.icon}
                    onSelect={() => (action.mode ? enter(action.mode) : action.run?.())}
                  >
                    {action.title}
                    {action.mode && "…"}
                  </Row>
                ))}
              </CommandGroup>
            )}
            {shownSettings.length > 0 && (
              <CommandGroup heading="Settings">
                {shownSettings.map((entry) => (
                  <Row
                    key={entry.href}
                    value={`setting:${entry.href}`}
                    icon={GearSixIcon}
                    onSelect={() => go(entry.href)}
                  >
                    <Label name={entry.title} />
                    <Aside>{entry.page}</Aside>
                  </Row>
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
                  <Row
                    key={entry.href + entry.name}
                    value={`variable:${entry.href}:${entry.name}`}
                    icon={KeyIcon}
                    onSelect={() => go(entry.href)}
                  >
                    <Label name={entry.name} />
                  </Row>
                ))}
              </CommandGroup>
            )}
            {!typed && <CommandGroup heading="Pages">{shownPages.map(pageRow)}</CommandGroup>}
          </>
        )}
        {(failed.length > 0 || (searchable && found.isError)) && !searching && (
          <CommandGroup>
            <Row value="retry" icon={ArrowClockwiseIcon} onSelect={() => found.refetch()}>
              <span className="text-muted-foreground">
                {found.isError
                  ? "Couldn’t search. Try again"
                  : `Couldn’t search ${failed.map((type) => types[type].title.toLowerCase()).join(", ")}. Try again`}
              </span>
            </Row>
          </CommandGroup>
        )}
      </CommandList>
    </Command>
  )

  function workspaceRow({ id, name }: { id: string; name: string }) {
    return (
      <Row
        key={id}
        value={`workspace:${id}`}
        icon={SwapIcon}
        onSelect={() => {
          onClose()
          setWorkspace(id)
        }}
      >
        <Label name={name} />
      </Row>
    )
  }
  function pageRow({ href, title, icon }: { href: string; title: string; icon: Icon }) {
    return (
      <Row key={href} value={`page:${href}`} icon={icon} onSelect={() => go(href)}>
        {title}
      </Row>
    )
  }
}

/** Finger-sized on a phone, compact beside a keyboard; cmdk's own check marks nothing here. */
const row = "max-sm:min-h-11 [&_[data-slot=command-check]]:hidden"

function Row({
  icon: Icon,
  children,
  ...item
}: {
  value: string
  icon: Icon
  onSelect: () => void
  children: React.ReactNode
}) {
  return (
    <CommandItem {...item} className={row}>
      <Icon className="text-muted-foreground" />
      {children}
    </CommandItem>
  )
}

function Label({ name, online }: { name: string; online?: boolean }) {
  return (
    <span className="flex min-w-0 flex-1 items-center gap-2" title={name}>
      <span className="truncate-x trim-cap">{name}</span>
      {online !== undefined && <StatusDot online={online} letters={/^[a-z]/.test(name) ? "small" : undefined} />}
    </span>
  )
}

/** What tells a row from its namesakes, on the right; it gives way to the name first. */
function Aside({ children }: { children?: React.ReactNode }) {
  if (!children) return null
  return <span className="max-w-1/2 shrink-0 truncate text-xs font-normal text-muted-foreground">{children}</span>
}

const machineText = (machine: Machine) => `${machine.alias} ${machine.assigned_ip ?? ""}`
const machineItem = (machine: Machine): SearchItem => ({
  id: machine.id,
  name: machine.alias,
  address: machine.assigned_ip,
  online: machine.online,
})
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
