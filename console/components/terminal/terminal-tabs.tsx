"use client"

import { ListIcon, WarningCircleIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useEffect, useState } from "react"
import { createPortal } from "react-dom"
import { meQuery, useApiQuery, useMachine } from "@/lib/api"
import { useKeepCount, useLastCount, useLastCounts } from "@/lib/last-count"
import { lookNumber, lookOf, patienceMs, useTold } from "@/lib/terminal/details"
import { paneIds } from "@/lib/terminal/panes"
import { useHydrated } from "@/lib/use-hydrated"
import { cn } from "@/lib/utils"
import { useWorkspaceId } from "@/lib/workspace"
import { ErrorMessage } from "@/components/error-reference"
import { DropZones, useTerminalDrag, type DragSource } from "@/components/terminal/drag"
import { isLimitReached, LimitReached } from "@/components/limit-reached"
import { PaneArea } from "@/components/terminal/pane-layout"
import { layoutKey, type Pane, type Tab, type Target } from "@/components/terminal/pane-state"
import { NewTab, TabChip } from "@/components/terminal/tab-strip"
import {
  ClosePane,
  Frame,
  TabHeader,
  TerminalPage,
  TopBar,
  type PaneControls,
} from "@/components/terminal/terminal-page"
import { TabSkeleton } from "@/components/terminal/program-status"
import { SurfaceLoading } from "@/components/terminal/terminal-surface"
import { chipId, panelId, useTerminals } from "@/components/terminal/use-terminals"
import { Button } from "@/components/button"
import { TextSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"

/** Height of the tab strip. */
const stripHeight = "2.25rem"

type Props = {
  id?: string
  /** Opens with a new terminal on this machine. */ start?: { machine: string; workspace: string }
}

/**
 * Terminals as tabs on one page, like the Paperboat app's: the bar of the pane with the keyboard, a strip of the open
 * terminals and a "+" that starts another on the same machine (the arrow beside it, on any machine). A tab splits into
 * panes, right and down, each its own terminal; not on a phone. A new terminal is there at once and takes keys; the
 * shell joins it when the machine has started it. Every terminal stays connected while another is shown, so switching never reconnects.
 * Closing a tab or a pane only leaves it; the shell keeps running (the power button in its bar ends it).
 */
export function TerminalTabs(props: Props) {
  // What this browser remembers is read once, on the client, under the account and workspace it was saved for.
  const hydrated = useHydrated()
  const me = useApiQuery(meQuery)
  const workspace = useWorkspaceId()
  if (!hydrated || me.isPending) return <TerminalLoading />
  return <Terminals {...props} layout={me.data && layoutKey(me.data.id, workspace)} />
}

/** The page before it knows which terminals are open: its bar and strip, with as many tabs as there were the last time. */
export function TerminalLoading() {
  const tabs = useLastCount(tabsKey, undefined) ?? 1
  const looks = useLastCounts(looksKey, undefined)
  const look = (tab: number) => lookOf(looks?.[tab] ?? 0)
  return (
    // Seen also while the page around it is not (ServerData): it is the same before and after.
    <div className="visible flex h-svh flex-col bg-background">
      <TopBar
        actions={
          <div className="flex shrink-0 items-center gap-2">
            <Skeleton className="h-6 w-14 max-sm:hidden" />
            <Skeleton className="h-8 w-14" />
          </div>
        }
      >
        <span>
          <ListIcon aria-hidden className="size-4 sm:hidden" />
          <span className="max-sm:sr-only">Terminals</span>
        </span>
        <TextSkeleton className="w-14" />
        <TextSkeleton className="w-18" />
      </TopBar>
      <div
        className="flex shrink-0 items-center gap-1 overflow-hidden border-b border-divider px-2"
        style={{ height: stripHeight }}
      >
        {Array.from({ length: tabs }, (_, tab) => (
          <span key={tab} className="flex h-7 w-44 shrink-0 items-center gap-x-1.5 px-2.5 sm:w-56">
            {look(tab) ? <TabSkeleton look={look(tab)!} /> : <TextSkeleton className="w-18" />}
          </span>
        ))}
      </div>
      <SurfaceLoading />
    </div>
  )
}

const tabsKey = "terminal-tabs:{workspace}"
const looksKey = "terminal-tab-looks:{workspace}"

/** How the tab at a place looked the last time, while its terminal has not said what it shows; what they look like is kept. */
function useTabLooks(tabs: { key: string; id: string; name: string }[]) {
  const told = useTold()
  const [waits, setWaits] = useState(true)
  useEffect(() => {
    const over = setTimeout(() => setWaits(false), patienceMs)
    return () => clearTimeout(over)
  }, [])
  const last = useLastCounts(looksKey, undefined)
  const keepCount = useKeepCount()
  const kept = (at: number) => (waits && told[tabs[at].id] === undefined && last?.[at]) || 0
  useEffect(() => {
    const now = tabs.map(({ key, id, name }, at) => {
      const chip = document.getElementById(chipId(key))
      const [shown, word] = ["name", "word"].map((part) => chip?.querySelector<HTMLElement>(`[data-tab-${part}]`))
      const state = told[id]?.status?.state
      if (!shown || !told[id] || (shown.textContent === name && !state)) return kept(at)
      return lookNumber({
        width: shown.offsetWidth,
        state,
        word: Boolean(word && word.offsetTop < shown.offsetTop + shown.offsetHeight),
      })
    })
    if (now.join() !== last?.join()) keepCount(looksKey, now.join("."))
  })
  return (at: number) => lookOf(kept(at))
}

function Terminals({ id, start, layout }: Props & { layout?: string }) {
  const terminals = useTerminals(id, start, layout)
  const { open, tab: current, info, here, blocked, target, narrow } = terminals
  const [header, setHeader] = useState<HTMLElement | null>(null)
  const drag = useTerminalDrag(terminals.showTab, terminals.dropOnStrip)
  useLastCount(tabsKey, narrow ? open.panes.length : open.tabs.length)

  // A phone has no panes: each pane of a split is a tab of its own in the strip, and the split stays as it is.
  const panesOf = (tab: Tab) => (narrow ? paneIds(tab.tree) : [tab.pane])
  const before = useTabLooks(
    open.tabs.flatMap((tab) =>
      panesOf(tab).map((key) => ({
        key: narrow ? key : tab.key,
        id: info.get(key)?.pane.id ?? "",
        name: info.get(key)?.name ?? "",
      })),
    ),
  )

  if (!current) {
    return (
      <Frame>
        <TopBar />
        <Problem title="No machine chosen" detail="Start a terminal from Terminals." />
      </Frame>
    )
  }
  const { tabs } = open
  const chips = tabs.flatMap((tab, index) =>
    panesOf(tab).map((key) => ({
      tab,
      index,
      chip: narrow ? key : tab.key,
      ...info.get(key)!,
    })),
  )
  const chosen = narrow ? current.pane : current.key
  const { dragged } = drag
  // What is dragged takes no drop from itself.
  const own =
    dragged &&
    (dragged.kind === "pane"
      ? [dragged.pane]
      : paneIds(tabs.find((one) => one.key === dragged.key)?.tree ?? { pane: "" }))
  const several = new Set(chips.map(({ machine }) => machine?.id)).size > 1
  return (
    <div className="flex h-svh flex-col bg-background">
      {/* The shown terminal's bar comes here (see TopBar). */}
      <div ref={setHeader} className="h-(--header-height) shrink-0" />
      <div
        className="relative flex shrink-0 items-center gap-1 border-b border-divider px-2"
        style={{ height: stripHeight }}
        {...drag.strip}
      >
        <div
          role="tablist"
          aria-label="Terminals"
          className="no-scrollbar flex min-w-0 items-center gap-1 overflow-x-auto"
        >
          {chips.map(({ tab, index, chip, pane, machine, name, named }, at) => (
            <TabChip
              key={chip}
              tabKey={chip}
              panelKey={tab.key}
              terminal={{ id: pane.id, name, named }}
              before={before(at)}
              machine={machine}
              showMachine={several}
              selected={chip === chosen}
              closable={chips.length > 1}
              onSelect={() => (narrow ? terminals.showPane(pane.key) : terminals.selectTab(tab.key))}
              onClose={(on) => (narrow ? terminals.close(pane.key, on) : terminals.closeWhere([tab.key], on))}
              onCloseOthers={() =>
                narrow
                  ? terminals.closeOthers(pane.key)
                  : terminals.closeWhere(tabs.filter((one) => one !== tab).map((one) => one.key))
              }
              onNew={machine && (() => terminals.add(machine, pane.workspace))}
              splits={!narrow}
              splitsHere={!!machine && !(tab === current && blocked)}
              onSplit={(direction, on) => terminals.split(tab.key, direction, on)}
              onNextPane={paneIds(tab.tree).length > 1 ? () => terminals.nextPane(tab.key) : undefined}
              onToTab={paneIds(tab.tree).length > 1 ? () => terminals.toTab(tab.pane) : undefined}
              onMoveInto={
                tab === current
                  ? undefined
                  : (side) => terminals.dropOnPane({ kind: "tab", key: tab.key }, current.pane, side)
              }
              onMoveLeft={index > 0 ? () => terminals.dropOnStrip({ kind: "tab", key: tab.key }, index - 1) : undefined}
              onMoveRight={
                index < tabs.length - 1
                  ? () => terminals.dropOnStrip({ kind: "tab", key: tab.key }, index + 2)
                  : undefined
              }
              drag={narrow ? undefined : drag.source({ kind: "tab", key: tab.key })}
              over={drag.chip(tab.key)}
              onStep={(to) => {
                const next = chips.at(to === "first" ? 0 : to === "last" ? -1 : (at + to) % chips.length)!
                if (narrow) terminals.showPane(next.pane.key, "tab")
                else terminals.selectTab(next.tab.key, "tab")
              }}
            />
          ))}
        </div>
        {drag.insertAt !== undefined && (
          <span className="absolute inset-y-1 w-0.5 bg-brand" style={{ left: drag.insertAt }} aria-hidden />
        )}
        <NewTab
          here={target}
          blocked={blocked}
          onNew={(machine) =>
            terminals.add(machine, machine.id === here?.id ? terminals.shown?.pane.workspace : undefined)
          }
        />
      </div>
      <div className="relative min-h-0 flex-1">
        {tabs.map((tab) => (
          // Hidden tabs keep their size and connection; `inert` also takes them out of the tab order.
          <div
            key={tab.key}
            id={panelId(tab.key)}
            role="tabpanel"
            aria-labelledby={chipId(narrow ? tab.pane : tab.key)}
            className={cn("absolute inset-0", tab !== current && "invisible")}
            inert={tab !== current}
          >
            <PaneArea
              tab={tab}
              shown={tab === current}
              narrow={narrow}
              element={(pane) => info.get(pane)?.pane.element}
              onSizes={(path, sizes) => terminals.resize(tab.key, path, sizes)}
              onDividerReleased={terminals.keyboardHere}
            />
          </div>
        ))}
        {dragged && own && !narrow && (
          <DropZones
            own={own}
            onDrop={(at, side) => {
              terminals.dropOnPane(dragged, at, side)
              drag.end()
            }}
          />
        )}
      </div>
      {/* One flat list, so that no change of layout mounts a terminal again; each is drawn in its pane's element. */}
      {open.panes.map((pane) => (
        <PaneView
          key={pane.key}
          pane={pane}
          tab={tabs.find((tab) => paneIds(tab.tree).includes(pane.key))!}
          current={current}
          header={header}
          terminals={terminals}
          drag={narrow ? undefined : drag.source({ kind: "pane", pane: pane.key })}
        />
      ))}
    </div>
  )
}

function PaneView({
  pane,
  tab,
  current,
  header,
  terminals,
  drag,
}: {
  pane: Pane
  tab: Tab
  current: Tab
  header: HTMLElement | null
  terminals: ReturnType<typeof useTerminals>
  drag?: DragSource
}) {
  const { narrow } = terminals
  const several = paneIds(tab.tree).length > 1
  const active = tab === current && tab.pane === pane.key
  const controls: PaneControls = {
    split: narrow ? undefined : (direction, on) => terminals.split(tab.key, direction, on),
    machine: terminals.here?.id,
    blocked: terminals.blocked,
    toTab: several ? () => terminals.toTab(pane.key) : undefined,
    drag: several ? drag : undefined,
    zoom: several && !narrow ? terminals.zoom : undefined,
    zoomed: tab.zoomed,
    close: several ? () => terminals.close(pane.key) : undefined,
    titled: several && !narrow,
  }
  return createPortal(
    <div
      data-pane={pane.id}
      data-pane-key={pane.key}
      data-pane-active={active || undefined}
      // The pane without the keyboard is a little dimmed.
      className={cn("h-full", several && !active && "[&_.terminal-host]:opacity-60")}
      onPointerDownCapture={(event) => {
        if (active) return
        terminals.select(pane.key)
        // A press beside the terminal (its line, its margin) moves the keyboard too, unless it selected text.
        const element = event.currentTarget
        element.addEventListener("click", () => window.getSelection()?.isCollapsed && terminals.keyboardHere(), {
          once: true,
        })
      }}
      onFocusCapture={(event) => {
        // A terminal takes the focus as it starts; only the pane with the keyboard keeps it.
        if (active || !(event.target instanceof HTMLTextAreaElement)) return
        const own = terminals.shown?.pane.element.querySelector<HTMLElement>(".terminal-host textarea")
        if (own) own.focus()
        else event.target.blur()
      }}
    >
      <TabHeader value={{ slot: header, shown: active, pane: controls }}>
        {pane.error ? (
          <StartFailed machine={pane.machine} error={pane.error} onRetry={() => terminals.retry(pane.key)} />
        ) : (
          <TerminalPage
            id={pane.id}
            machine={pane.machine}
            shell={pane.shell}
            active={active}
            shown={active || (tab === current && !narrow && !tab.zoomed)}
            onEnded={terminals.open.panes.length > 1 ? () => terminals.close(pane.key) : undefined}
          />
        )}
      </TabHeader>
    </div>,
    pane.element,
    pane.key,
  )
}

function StartFailed({ machine, error, onRetry }: { machine?: Target; error: unknown; onRetry: () => void }) {
  const { data } = useMachine(machine?.id)
  const title = `Couldn’t start a shell on ${machine?.name || data?.alias || "your machine"}`
  return (
    <Frame>
      <TopBar>
        <span className="text-sm text-muted-foreground">New terminal</span>
      </TopBar>
      {isLimitReached(error) ? (
        <main className="flex flex-1 flex-col items-center justify-center gap-3 p-8 text-center">
          <p className="font-medium">{title}</p>
          <LimitReached error={error} />
          <ClosePane />
        </main>
      ) : (
        <Problem title={title} detail={<ErrorMessage error={error} />} retry={onRetry} />
      )}
    </Frame>
  )
}

function Problem({ title, detail, retry }: { title: string; detail: React.ReactNode; retry?: () => void }) {
  return (
    <main className="flex flex-1 flex-col items-center justify-center gap-2 p-8 text-center">
      <WarningCircleIcon className="size-6 text-muted-foreground" />
      <p className="font-medium">{title}</p>
      <p className="max-w-sm text-sm text-muted-foreground">{detail}</p>
      <div className="mt-2 flex gap-2">
        {retry && (
          <Button variant="outline" size="lg" onClick={retry}>
            Retry
          </Button>
        )}
        <Button variant="outline" nativeButton={false} render={<Link href="/terminals" />}>
          All terminals
        </Button>
      </div>
      <ClosePane />
    </main>
  )
}
