"use client"

import {
  ArrowsOutIcon,
  CircleNotchIcon,
  DotsThreeVerticalIcon,
  ListIcon,
  MagnifyingGlassIcon,
  PaletteIcon,
  PowerIcon,
  RecordIcon,
  SquareIcon,
  StopIcon,
  UploadSimpleIcon,
  UsersIcon,
  XIcon,
} from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { Children, createContext, Fragment, useContext, useEffect, useRef, useState } from "react"
import { createPortal } from "react-dom"
import { toast } from "sonner"
import { useIsMobile } from "@/hooks/use-mobile"
import { ApiError, meQuery, useApiQuery, useMachine } from "@/lib/api"
import { vaultUnlocked } from "@/lib/envvault/crypto"
import { cn } from "@/lib/utils"
import {
  recordingMessage,
  recordingNeedsEnv,
  recordingNeedsViewer,
  recordingControlSentence,
  recordingWorkspaceFor,
  startRecording,
} from "@/lib/recordings"
import { closeTerminal, startingSession, terminalKeys, terminalQuery, type StartedShell } from "@/lib/terminal/queries"
import {
  terminalCanAttach,
  useTerminalConnection,
  type HostParticipant,
  type TerminalSession,
} from "@/lib/terminal/use-terminal-connection"
import { terminalLabel, usePublishedDetails, useShown } from "@/lib/terminal/details"
import { shortcutNames, type Direction } from "@/lib/terminal/panes"
import { useTerminalTheme } from "@/lib/terminal/use-terminal-theme"
import type { TerminalTheme } from "@/lib/terminal/themes"
import { Logo } from "@/components/logo"
import type { DragSource } from "@/components/terminal/drag"
import type { Target } from "@/components/terminal/pane-state"
import { SplitItems } from "@/components/terminal/split-menu"
import { RecChip, TerminalSurface } from "@/components/terminal/terminal-surface"
import { TerminalThemeChoices, TerminalThemeMenu, themeMenuClass } from "@/components/terminal/terminal-theme-menu"
import { Dialog, DialogContent } from "@/components/dialog"
import { EnvVaultSetup } from "@/components/environment/env-vault-setup"
import { TerminalShareDialog } from "@/components/terminal/terminal-share-dialog"
import { searchShortcutName, TerminalSearch, useSearchShortcut } from "@/components/terminal/terminal-search"
import { UploadDialog } from "@/components/terminal/upload-dialog"
import { PersonAvatar, peopleIn, personName, TerminalPeople } from "@/components/terminal/terminal-people"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/alert-dialog"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/breadcrumb"
import { Button } from "@/components/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/dropdown-menu"
import { Skeleton } from "@/components/ui/skeleton"
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@/components/context-menu"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { ErrorMessage } from "@/components/error-reference"
import { TextButton } from "@/components/text-button"
import { setWorkspace } from "@/lib/workspace"

/**
 * A terminal on its own page, outside the console's sidebar: a top bar, the terminal and the
 * People panel. It is what every "open" leads to, and the page you share.
 *
 * A terminal started on this page shows at once from its `machine`, before it has an id or the server has described it.
 */
export function TerminalPage({
  id,
  machine,
  shell,
  active,
  shown,
  onEnded,
}: {
  /** "" while the shell is being started. */
  id: string
  machine?: { id: string; name: string }
  shell?: StartedShell
  /** Has the bar, the tab's title and the keyboard. A pane without it keeps its connection. */
  active: boolean
  /** Is on the page, with the keyboard or beside the pane that has it. */
  shown: boolean
  /** After the terminal was closed for everyone; without it the page goes to the list. */
  onEnded?: () => void
}) {
  const query = useApiQuery({ ...terminalQuery(id), enabled: Boolean(id) })
  const alias = useMachine(machine && !machine.name ? machine.id : null).data?.alias
  const session =
    query.data ?? (machine && startingSession({ id: machine.id, name: machine.name || alias || "" }, shell))
  if (!session && query.isPending) {
    return (
      <Frame>
        <TopBar>
          <Skeleton className="h-4 w-32" />
        </TopBar>
        <div className="flex-1 bg-muted/40" />
      </Frame>
    )
  }
  // A failed refresh (console API down, server restart) keeps the open terminal: only a first load that failed, or a
  // terminal that is gone or no longer shared with you (403/404), replaces it.
  const missing = query.isError && query.error instanceof ApiError && [403, 404].includes(query.error.status)
  if (!session || missing) {
    return (
      <Frame>
        <TopBar />
        <main className="flex flex-1 items-center justify-center p-8 text-center">
          <div className="max-w-sm">
            <p className="font-medium">{missing ? "Terminal not found" : "Couldn’t load this terminal"}</p>
            <p className="mt-1 text-sm text-muted-foreground">
              {missing
                ? "This terminal is closed or not shared with you. Ask the person who shared it."
                : "Check your connection and try again."}
            </p>
            <Button variant="outline" className="mt-4" nativeButton={false} render={<Link href="/terminals" />}>
              All terminals
            </Button>
            <ClosePane />
          </div>
        </main>
      </Frame>
    )
  }
  // Mounted once: later polls update the panel and title without restarting the terminal.
  // Keyed by whether it can attach: a session first read as closed or not yet running (just
  // created) gets a fresh connection when a later poll shows it running, instead of staying closed.
  return (
    <TerminalRoom
      key={String(terminalCanAttach(session))}
      session={session}
      starting={!query.data}
      active={active}
      shown={shown}
      onEnded={onEnded}
    />
  )
}

export function Frame({ children }: { children: React.ReactNode }) {
  // Under the terminal tabs the page is its pane; alone it is the whole window.
  const tab = useContext(TabHeader)
  return (
    <div className={cn("flex min-h-0 flex-col bg-background", tab ? "h-full overflow-auto" : "h-svh")}>{children}</div>
  )
}

/** What a pane under the terminal tabs can do; `zoom` and `close` only when its tab has several. */
export type PaneControls = {
  split?: (direction: Direction, on?: Target) => void
  /** The machine this pane's split opens on, and whether no terminal can start there. */
  machine?: string
  blocked?: boolean
  /** Only when the tab has several panes, as dragging the pane by its title is. */
  toTab?: () => void
  drag?: DragSource
  zoom?: () => void
  zoomed?: boolean
  close?: () => void
  /** The pane has a line of its own with its name and closing it. */
  titled?: boolean
}

/** Under the terminal tabs: the place above the strip where the bar of the pane with the keyboard goes. */
export const TabHeader = createContext<{ slot: HTMLElement | null; shown: boolean; pane: PaneControls } | null>(null)

/** Showing the pane with the keyboard alone. Splitting is in the menus of tabs and panes, on keys and by dragging. */
function PaneActions() {
  const pane = useContext(TabHeader)?.pane
  if (!pane?.zoom) return null
  return (
    <Action
      tool={{
        label: "Zoom pane",
        hint: shortcutNames(/^Mac/i.test(navigator.platform)).zoom,
        pressed: !!pane.zoomed,
        icon: <SquareIcon />,
        onClick: pane.zoom,
      }}
    />
  )
}

/** For a pane that has no terminal to show, so no line of its own to close it from. */
export function ClosePane() {
  const close = useContext(TabHeader)?.pane.close
  if (!close) return null
  return (
    <Button variant="secondary" className="mt-4" onClick={close}>
      Close pane
    </Button>
  )
}

/**
 * The terminal page's only chrome, built like the console's page header: a breadcrumb on the
 * left (the boat, then where this terminal lives) and the actions on the right.
 */
export function TopBar({ children, actions }: { children?: React.ReactNode; actions?: React.ReactNode }) {
  const tab = useContext(TabHeader)
  const crumbs = Children.toArray(children)
  const bar = (
    <header className="flex h-(--header-height) shrink-0 items-center gap-2 border-b px-4 md:px-6">
      <Breadcrumb className="min-w-0 flex-1">
        <BreadcrumbList className="flex-nowrap text-sm">
          {/* Beside a terminal's tools a phone has room for the way back and the title only. */}
          <BreadcrumbItem className={cn(actions && "max-sm:hidden")}>
            <BreadcrumbLink aria-label="Paperboat" className="text-foreground" render={<Link href="/" />}>
              <Logo className="h-[18px]" />
            </BreadcrumbLink>
          </BreadcrumbItem>
          {crumbs.map((crumb, index) => (
            <Fragment key={index}>
              <BreadcrumbSeparator className={cn(actions && "max-sm:hidden")} />
              {/* What leads here keeps its place; the last, the terminal's own name, is cut in what is left. */}
              <BreadcrumbItem
                className={cn(
                  index < crumbs.length - 1 ? "max-w-40 shrink-0 xl:max-w-80" : "min-w-0",
                  actions && index > 0 && index < crumbs.length - 1 && "max-sm:hidden",
                )}
              >
                {crumb}
              </BreadcrumbItem>
            </Fragment>
          ))}
        </BreadcrumbList>
      </Breadcrumb>
      {actions}
    </header>
  )
  if (!tab) return bar
  return tab.shown && tab.slot ? createPortal(bar, tab.slot) : null
}

/** One thing to do with the terminal: a button of the bar, or an entry of a phone's menu. */
type Tool = {
  label: string
  icon: React.ReactNode
  /** The shortcut, in the tooltip. */
  hint?: string
  /** For a button that stays on. */
  pressed?: boolean
  onClick: () => void
  disabled?: boolean
  destructive?: boolean
}

/** An icon button with its name in a tooltip, the size of the header's other controls. */
function Action({ tool }: { tool: Tool | false }) {
  if (!tool) return null
  const { label, icon, hint, pressed, onClick, disabled } = tool
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Button
            size="icon-lg"
            variant="ghost"
            aria-label={label}
            aria-pressed={pressed}
            disabled={disabled}
            onClick={onClick}
            className={cn("text-muted-foreground hover:text-foreground", pressed && "bg-accent text-foreground")}
          />
        }
      >
        {icon}
      </TooltipTrigger>
      <TooltipContent side="bottom">
        {label}
        {hint && ` (${hint})`}
      </TooltipContent>
    </Tooltip>
  )
}

/**
 * The terminal with its bar and People panel. `guest` is someone who joined with a code: no
 * account, so nothing here may call account APIs (they would send a guest to sign-in).
 */
export function TerminalRoom({
  session,
  starting = false,
  guest = false,
  active = true,
  shown = true,
  onEnded,
}: {
  session: TerminalSession
  /** `session` is this page's own guess until the server's arrives: nothing can be shared or closed yet. */
  starting?: boolean
  guest?: boolean
  /** False under a tab that is not shown. */
  active?: boolean
  shown?: boolean
  onEnded?: () => void
}) {
  const router = useRouter()
  const { theme } = useTerminalTheme()
  const hostRef = useRef<HTMLDivElement>(null)
  const { data: target } = useMachine(guest ? null : session.target.machine_id)
  const connection = useTerminalConnection({
    session,
    theme,
    hostRef,
    accessMethod: guest ? "code" : "account",
    targetPlatform: target?.platform,
    shown,
  })
  const { data: me } = useApiQuery({ ...meQuery, enabled: !guest })
  const recordingWorkspace = recordingWorkspaceFor(session, me?.id)
  // The last recording made here, which the closed terminal offers to play.
  const [recordingId, setRecordingId] = useState<string>()
  if (connection.recording && connection.recording.id !== recordingId) setRecordingId(connection.recording.id)
  // One request at a time: the button waits, and stays waiting for a moment after a start, so an impatient second click
  // cannot land on the Stop that takes its place.
  const [choosingPassword, setChoosingPassword] = useState(false)
  const queryClient = useQueryClient()
  const record = useMutation({
    mutationFn: async (want: "start" | "stop") => {
      const code =
        want === "stop"
          ? await connection.controlRecording("record-stop")
          : await startRecording(connection.controlRecording, recordingWorkspace)
      if (want === "start" && !code) await new Promise((resolve) => setTimeout(resolve, 1000))
      return code
    },
    onSuccess: (code) => {
      if (code) return void toast.error(recordingControlSentence(code))
      void queryClient.invalidateQueries({ queryKey: ["recordings"] })
    },
    onError: (error) => {
      // No environment password yet: it is chosen here, and the recording starts.
      if (error.message === recordingNeedsEnv) return setChoosingPassword(true)
      // Nobody may replay: it opens the policy file of the machine's team, where the rules are.
      const openPolicy = () => {
        if (recordingWorkspace) setWorkspace(recordingWorkspace)
        router.push("/access")
      }
      const fix = error.message === recordingNeedsViewer ? { label: "Allow replay", onClick: openPolicy } : undefined
      toast.error(recordingMessage(error), fix && { action: fix })
    },
  })
  const isOwner = session.role === "owner"
  usePublishedDetails(session.id, connection.title, connection.details)
  const name = terminalLabel(session, useShown(session.id))
  const attached = connection.details?.participants
  useNames(session, starting, attached)
  const people = attached && peopleIn(attached, session)
  // People opens by default once someone else is involved; a terminal of your own starts clean. On a phone it would
  // cover the terminal, so there it waits to be opened.
  const phone = useIsMobile()
  // In a split tab a pane is small: People waits to be opened there too, and each pane names and closes itself.
  const pane = useContext(TabHeader)?.pane
  const [peopleChosen, setPeopleOpen] = useState<boolean>()
  const [othersAtStart, setOthersAtStart] = useState<boolean>()
  if (people && othersAtStart === undefined) setOthersAtStart(!guest && (!isOwner || people.length > 1))
  // A closed terminal has nobody in it and nothing to record, share or close.
  const over = connection.phase === "closed"
  const mac = typeof navigator !== "undefined" && /^Mac/i.test(navigator.platform)
  const peopleOpen = !over && (peopleChosen ?? (othersAtStart && !phone && !pane?.close))
  const [shareOpen, setShareOpen] = useState(false)
  const [closing, setClosing] = useState(false)
  const [uploading, setUploading] = useState(false)
  // How often search was asked for while open; 0: closed.
  const [searching, setSearching] = useState(0)
  const openSearch = () => setSearching((times) => times + 1)
  const closeSearch = () => {
    setSearching(0)
    connection.focus()
  }
  useSearchShortcut(active && !over, openSearch)

  useEffect(() => {
    if (active) document.title = `${name} · Paperboat`
  }, [name, active])

  const attachedNow = connection.phase === "attached"
  const fit = () => {
    connection.focus()
    connection.fitToWindow().catch(() => toast.error("Couldn’t resize the terminal. Try again."))
  }
  // Recording by hand is for the terminal's owner; the machine applies the team's rules, or your own key.
  const recordTool: Tool | false = isOwner &&
    !over && {
      label: record.isPending
        ? record.variables === "start"
          ? "Starting recording…"
          : "Stopping recording…"
        : connection.recording
          ? "Stop recording"
          : "Start recording",
      icon: record.isPending ? (
        <CircleNotchIcon className="animate-spin" />
      ) : connection.recording ? (
        <StopIcon />
      ) : (
        <RecordIcon />
      ),
      disabled: !attachedNow || record.isPending,
      onClick: () => {
        // Focus stays on this button after a click, so the next Space or Enter typed into the shell would toggle recording.
        connection.focus()
        record.mutate(connection.recording ? "stop" : "start")
      },
    }
  const searchTool: Tool | false = !over && {
    label: "Search",
    hint: searchShortcutName(mac),
    pressed: searching > 0,
    icon: <MagnifyingGlassIcon />,
    onClick: searching ? closeSearch : openSearch,
  }
  const uploadTool: Tool | false = isOwner &&
    !over && {
      label: "Upload files",
      icon: <UploadSimpleIcon />,
      disabled: !attachedNow || connection.upload.busy,
      onClick: () => setUploading(true),
    }
  const closeTool: Tool | false = session.can_manage &&
    !over && {
      label: "Close terminal",
      icon: <PowerIcon />,
      destructive: true,
      disabled: starting,
      onClick: () => setClosing(true),
    }

  return (
    <Frame>
      <TopBar
        actions={
          <div className="flex shrink-0 items-center gap-1">
            <PaneActions />
            {connection.recording && <RecChip className="mr-1" />}
            <div className="flex items-center gap-1 max-sm:hidden">
              <Action tool={recordTool} />
              <Action tool={searchTool} />
              {/* Terminal tools, then who's here, then Share: the primary action sits last. */}
              <Action tool={uploadTool} />
              <Action
                tool={
                  connection.role !== "viewer" &&
                  !over && {
                    label: "Use my window size",
                    icon: <ArrowsOutIcon />,
                    disabled: !attachedNow,
                    onClick: fit,
                  }
                }
              />
              <TerminalThemeMenu />
              <Action tool={closeTool} />
              {!over && (
                <>
                  <span className="mx-1.5 h-5 w-px bg-border" aria-hidden />
                  <Button
                    type="button"
                    variant="ghost"
                    onClick={() => setPeopleOpen(!peopleOpen)}
                    aria-pressed={peopleOpen}
                    aria-label={`People (${people?.length ?? 0})`}
                    className={cn(
                      "gap-1.5 border-0 px-1 text-sm font-normal hover:bg-accent active:not-aria-[haspopup]:translate-y-0 sm:pr-2.5 dark:hover:bg-accent",
                      peopleOpen && "bg-accent",
                    )}
                  >
                    {people?.length ? (
                      <span className="flex -space-x-1 *:ring-2 *:ring-background">
                        {people.slice(0, 3).map((person) => (
                          <PersonAvatar
                            key={`${person.accountId}:${person.agent}`}
                            accountId={person.accountId}
                            name={personName(person, session, me?.id)}
                          />
                        ))}
                      </span>
                    ) : (
                      // As wide as the person who comes: the button's padding would move what is beside it.
                      <span className="flex size-6 items-center justify-center">
                        <UsersIcon className="size-4" />
                      </span>
                    )}
                    <span className="text-muted-foreground tabular-nums">{people?.length ?? 0}</span>
                  </Button>
                </>
              )}
            </div>
            {isOwner && !over && (
              <Button className="sm:ml-1" disabled={starting} onClick={() => setShareOpen(true)}>
                Share
              </Button>
            )}
            <MoreMenu
              tools={[recordTool, searchTool, uploadTool]}
              people={
                !over && {
                  label: `People (${people?.length ?? 0})`,
                  icon: <UsersIcon />,
                  onClick: () => setPeopleOpen(!peopleOpen),
                }
              }
              close={closeTool}
            />
          </div>
        }
      >
        {!guest && (
          <BreadcrumbLink className="shrink-0 sm:truncate" render={<Link href="/terminals" />}>
            <ListIcon aria-hidden className="size-4 sm:hidden" />
            <span className="max-sm:sr-only">Terminals</span>
          </BreadcrumbLink>
        )}
        {/* Your machine opens its page; someone else's narrows your Terminals list to it. */}
        {!guest &&
          (isOwner ? (
            <BreadcrumbLink
              className="truncate"
              render={<Link href={`/machines/${encodeURIComponent(session.target.machine_id)}/terminals`} />}
            >
              {session.target.name}
            </BreadcrumbLink>
          ) : (
            <BreadcrumbLink
              className="truncate"
              render={<Link href={`/terminals?machine=${encodeURIComponent(session.target.machine_id)}`} />}
            >
              {session.target.name}
            </BreadcrumbLink>
          ))}
        <span className="flex min-w-0 items-baseline gap-2">
          <BreadcrumbPage className="truncate font-medium">{name}</BreadcrumbPage>
          {connection.role === "viewer" && <span className="shrink-0 text-muted-foreground">Watching only</span>}
          {guest ? (
            <span className="hidden shrink-0 text-muted-foreground sm:inline">on {session.target.name} · Guest</span>
          ) : (
            !isOwner && <span className="hidden shrink-0 text-muted-foreground sm:inline">Shared with you</span>
          )}
        </span>
      </TopBar>

      <div className="relative flex min-h-0 flex-1">
        <div className="relative flex min-w-0 flex-1 flex-col">
          {pane?.titled && pane.close && (
            <PaneTitle
              name={name}
              watching={connection.role === "viewer"}
              theme={theme}
              pane={pane}
              onPress={connection.focus}
            />
          )}
          <div className="relative flex min-h-0 flex-1 flex-col">
            {searching > 0 && !over && (
              <TerminalSearch search={connection.search} asked={searching} onClose={closeSearch} />
            )}
            {connection.sizedElsewhere && (
              <Button
                variant="outline"
                // Below the search field, which has the corner while it is open.
                className={cn("absolute right-3 z-10 bg-popover shadow-sm", searching > 0 ? "top-14" : "top-2")}
                onClick={fit}
              >
                Sized by another window. Fit to this one
              </Button>
            )}
            <TerminalSurface
              recordingId={isOwner ? recordingId : undefined}
              connection={connection}
              hostRef={hostRef}
              theme={theme}
              machineName={session.target.name}
              onLeave={{ label: "All terminals", action: () => router.push("/terminals") }}
              className="flex-1"
            />
          </div>
        </div>
        {peopleOpen && (
          <TerminalPeople session={session} people={people} meId={me?.id} onClose={() => setPeopleOpen(false)} />
        )}
      </div>

      {isOwner && (
        <UploadDialog
          machineName={session.target.name}
          open={uploading}
          onOpenChange={setUploading}
          onFiles={(files) => void connection.upload.start(files)}
        />
      )}
      {isOwner && (
        <TerminalShareDialog session={session} attached={attached} open={shareOpen} onOpenChange={setShareOpen} />
      )}
      <Dialog
        open={choosingPassword}
        onOpenChange={(open) => {
          setChoosingPassword(open)
          // Closed at the optional passkey step: the vault is there, so the recording asked for starts.
          if (!open && vaultUnlocked()) record.mutate("start")
        }}
      >
        <DialogContent className="sm:max-w-md" aria-label="Choose an environment password">
          <EnvVaultSetup
            onDone={() => {
              setChoosingPassword(false)
              record.mutate("start")
            }}
          />
        </DialogContent>
      </Dialog>
      {closing && <CloseTerminal session={session} name={name} onClose={() => setClosing(false)} onEnded={onEnded} />}
    </Frame>
  )
}

/** In a split tab: which terminal this pane is, in its colours, closing it, and what moves it to another place. */
function PaneTitle({
  name,
  watching,
  theme,
  pane: { close, split, machine, blocked, toTab, drag },
  onPress,
}: {
  name: string
  watching: boolean
  theme: TerminalTheme
  pane: PaneControls
  /** A press on the line takes the keyboard from the terminal; this gives it back. */
  onPress: () => void
}) {
  // What is chosen takes the keyboard; leaving the menu without a choice returns it.
  const chosen = useRef(false)
  const choose = (action: () => void) => () => {
    chosen.current = true
    action()
  }
  return (
    <ContextMenu>
      <ContextMenuTrigger
        {...drag}
        onClick={onPress}
        className={cn(
          "flex h-6 shrink-0 items-center gap-3 border-b pr-1 pl-3 text-xs select-none",
          drag && "cursor-grab",
        )}
        style={{
          background: theme.background,
          color: `color-mix(in oklab, ${theme.foreground} 70%, transparent)`,
          borderColor: `color-mix(in oklab, ${theme.foreground} 10%, transparent)`,
        }}
      >
        <span className="min-w-0 flex-1 truncate">{name}</span>
        {watching && <span className="shrink-0">Watching only</span>}
        <TextButton
          aria-label={`Close ${name} pane`}
          title="Close pane. The shell keeps running."
          onClick={close}
          className="shrink-0 rounded-sm p-1 outline-none hover:bg-foreground/10 focus-visible:ring-2 focus-visible:ring-ring/30"
        >
          <XIcon className="size-3" />
        </TextButton>
      </ContextMenuTrigger>
      <ContextMenuContent
        finalFocus={() => {
          const acted = chosen.current
          chosen.current = false
          return !acted
        }}
      >
        {/* A right click or a long press gave this pane the keyboard first, so the split is its own. */}
        {split && (
          <>
            <SplitItems
              current={machine}
              here={!!machine && !blocked}
              onSplit={(direction, on) => choose(() => split(direction, on))()}
            />
            <ContextMenuSeparator />
          </>
        )}
        <ContextMenuItem inset disabled={!toTab} onClick={toTab && choose(toTab)}>
          Move pane to new tab
        </ContextMenuItem>
      </ContextMenuContent>
    </ContextMenu>
  )
}

/** A phone's bar has room for Share only: the other tools are here, each with its name. */
function MoreMenu({ tools, people, close }: { tools: (Tool | false)[]; people: Tool | false; close: Tool | false }) {
  // What was chosen takes the keyboard (the search field, a dialog); leaving the menu gives it back to the button.
  const chosen = useRef(false)
  const item = (tool: Tool | false) =>
    tool && (
      <DropdownMenuItem
        key={tool.label}
        variant={tool.destructive ? "destructive" : "default"}
        disabled={tool.disabled}
        className="min-h-10 text-sm"
        onClick={() => {
          chosen.current = true
          tool.onClick()
        }}
      >
        {tool.icon}
        {tool.label}
      </DropdownMenuItem>
    )
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <Button size="icon-lg" variant="ghost" aria-label="More" className="-mr-2 text-muted-foreground sm:hidden" />
        }
      >
        <DotsThreeVerticalIcon weight="bold" className="size-4" />
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        className="w-52"
        finalFocus={() => {
          const acted = chosen.current
          chosen.current = false
          return !acted
        }}
      >
        {tools.map(item)}
        <DropdownMenuSub>
          <DropdownMenuSubTrigger className="min-h-10 text-sm">
            <PaletteIcon />
            Theme
          </DropdownMenuSubTrigger>
          <DropdownMenuSubContent className={themeMenuClass}>
            <TerminalThemeChoices />
          </DropdownMenuSubContent>
        </DropdownMenuSub>
        {item(people)}
        {close && <DropdownMenuSeparator />}
        {item(close)}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function CloseTerminal({
  session,
  name,
  onClose,
  onEnded,
}: {
  session: TerminalSession
  name: string
  onClose: () => void
  onEnded?: () => void
}) {
  const router = useRouter()
  const queryClient = useQueryClient()
  const close = useMutation({
    mutationFn: () => closeTerminal(session.target.machine_id, session.id),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: terminalKeys.list })
      toast.success(`${name} closed`)
      if (onEnded) onEnded()
      else router.push("/terminals")
    },
  })
  return (
    <AlertDialog open onOpenChange={(next) => !next && !close.isPending && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Close {name}?</AlertDialogTitle>
          <AlertDialogDescription>
            The shell on {session.target.name} ends for everyone, along with anything running in it.
          </AlertDialogDescription>
        </AlertDialogHeader>
        {close.isError && (
          <p className="text-sm text-destructive">
            <ErrorMessage error={close.error} />
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={close.isPending}>Cancel</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            disabled={close.isPending}
            onClick={(event) => {
              event.preventDefault()
              close.mutate()
            }}
          >
            {close.isPending ? "Closing…" : "Close terminal"}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

/** Someone in the owner's terminal the server has not named yet: one refresh of /sharing asks for the name. */
function useNames(session: TerminalSession, starting: boolean, attached: HostParticipant[] | undefined) {
  const queryClient = useQueryClient()
  const asked = useRef(new Set<string>())
  useEffect(() => {
    // The first /sharing is on its way and names them; only the owner is told names.
    if (starting || session.role !== "owner") return
    const fresh = attached?.filter(
      ({ account_id: id }) =>
        id !== session.owner_account &&
        !asked.current.has(id) &&
        !session.people?.some((person) => person.account_id === id),
    )
    if (!fresh?.length) return
    fresh.forEach((person) => asked.current.add(person.account_id))
    void queryClient.invalidateQueries({ queryKey: terminalKeys.session(session.id) })
  }, [attached, session, starting, queryClient])
}
