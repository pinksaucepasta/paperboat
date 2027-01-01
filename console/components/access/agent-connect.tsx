"use client"

import { ArrowLeftIcon, CheckCircleIcon, CircleNotchIcon } from "@phosphor-icons/react"
import { useState, useSyncExternalStore } from "react"
import { clientConfigQuery, useApiQuery } from "@/lib/api"
import {
  mcpClientsQuery,
  mcpEndpoint,
  popularSetups,
  setups,
  signsInAt,
  type McpClient,
  type Setup,
} from "@/lib/mcp-agents"
import { cn } from "@/lib/utils"
import { Button } from "@/components/button"
import { CommandBlock } from "@/components/command-block"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/dialog"
import { SearchField } from "@/components/list-toolbar"
import { TextButton } from "@/components/text-button"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { Skeleton } from "@/components/ui/skeleton"

const noop = () => () => {}
const isWindows = () => /^Win/i.test(navigator.platform)

/** Connect an agent: pick the app, then its steps, until it shows up. */
export function ConnectAgent({
  onClose,
  onPermissions,
}: {
  onClose: () => void
  onPermissions: (agent: McpClient) => void
}) {
  const issuer = useApiQuery(clientConfigQuery).data?.issuer
  const windows = useSyncExternalStore(noop, isWindows, () => undefined)
  const [id, setId] = useState<string>()
  const url = issuer && mcpEndpoint(issuer)
  const all = url ? setups(url, { windows }) : undefined
  const setup = all?.find((entry) => entry.id === id)
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {setup ? `Connect ${setup.id === "other" ? "another agent" : setup.title}` : "Connect an agent"}
          </DialogTitle>
        </DialogHeader>
        {setup && url ? (
          <Steps
            setup={setup}
            waits={signsInAt(setup, url)}
            onBack={() => setId(undefined)}
            onPermissions={onPermissions}
          />
        ) : all ? (
          <Apps all={all} onChoose={setId} />
        ) : (
          <Skeleton className="h-64 w-full" />
        )}
      </DialogContent>
    </Dialog>
  )
}

/** The most used apps, a search over all of them, and "Another agent" for the rest. */
function Apps({ all, onChoose }: { all: Setup[]; onChoose: (id: string) => void }) {
  const [search, setSearch] = useState("")
  const [showAll, setShowAll] = useState(false)
  const q = search.trim().toLowerCase()
  const popular = popularSetups.flatMap((id) => all.find((setup) => setup.id === id) ?? [])
  const rest = all.filter((setup) => !popular.includes(setup) && setup.id !== "other")
  const shown = q
    ? // The id too: an app that was renamed is still found by its old name.
      [...popular, ...rest].filter((setup) => `${setup.title} ${setup.id}`.toLowerCase().includes(q))
    : showAll
      ? [...popular, ...rest]
      : popular
  const tile =
    "min-h-9 w-full surface rounded-lg px-3 py-1.5 text-left text-sm outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/30"
  return (
    <div className="flex flex-col gap-3">
      <SearchField value={search} onChange={setSearch} placeholder="Search apps" wide />
      <ul className="grid grid-cols-2 gap-2">
        {shown.map((setup) => (
          <li key={setup.id} className="flex">
            <button type="button" onClick={() => onChoose(setup.id)} data-connect={setup.id} className={tile}>
              {setup.title}
            </button>
          </li>
        ))}
        <li className="flex">
          <button type="button" onClick={() => onChoose("other")} data-connect="other" className={tile}>
            Another agent
          </button>
        </li>
        {!q && !showAll && (
          <li className="flex">
            <button type="button" onClick={() => setShowAll(true)} className={cn(tile, "text-muted-foreground")}>
              Show all
            </button>
          </li>
        )}
      </ul>
    </div>
  )
}

const ways = { hosted: "Hosted", local: "On this computer" }

function Steps({
  setup,
  waits,
  onBack,
  onPermissions,
}: {
  setup: Setup
  /** The agent shows up in the list once it signed in. */
  waits: boolean
  onBack: () => void
  onPermissions: (agent: McpClient) => void
}) {
  const [way, setWay] = useState<keyof typeof ways>("hosted")
  const local = way === "local" ? setup.local : undefined
  const steps = local ? [{ text: "", copy: { label: "Command", code: local } }] : setup.steps
  const note = local ? setup.localNote : setup.note
  return (
    <div className="flex min-w-0 flex-col gap-4 text-sm" data-setup={setup.id}>
      {setup.local && (
        <ToggleGroup
          value={[way]}
          onValueChange={(next) => next[0] && setWay(next[0] as keyof typeof ways)}
          variant="segmented"
          aria-label="Where it runs"
        >
          {Object.entries(ways).map(([id, title]) => (
            <ToggleGroupItem key={id} value={id}>
              {title}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      )}
      <ol className={cn("flex flex-col gap-3", steps.length > 1 && "list-decimal pl-5 marker:text-muted-foreground")}>
        {steps.map((step) => (
          <li key={step.text} className={cn(steps.length > 1 && "pl-1")}>
            <div className="flex min-w-0 flex-col gap-2">
              {step.text && (
                <span className="wrap-anywhere" data-sentence>
                  {step.text}
                </span>
              )}
              {step.copy && (
                <CommandBlock command={step.copy.code} label={`Copy ${step.copy.label.toLowerCase()}`} wrap="words" />
              )}
            </div>
          </li>
        ))}
      </ol>
      {note && <p className="text-muted-foreground">{note}</p>}
      {waits && !local && (
        <Waiting name={setup.id === "other" ? "the agent" : setup.title} onPermissions={onPermissions} />
      )}
      <div className="flex items-center justify-between">
        <Button size="lg" variant="outline" onClick={onBack}>
          <ArrowLeftIcon data-icon="inline-start" />
          All apps
        </Button>
        {setup.docs && (
          <a
            className="text-muted-foreground underline underline-offset-4 hover:text-foreground"
            href={setup.docs}
            target="_blank"
            rel="noreferrer"
          >
            Docs
          </a>
        )}
      </div>
    </div>
  )
}

/** Reads the list while it is on screen (a hidden tab does not poll) until an agent that was not there shows up. */
function Waiting({ name, onPermissions }: { name: string; onPermissions: (agent: McpClient) => void }) {
  // The newest come first, so a new one is on page 1.
  const agents = useApiQuery({ ...mcpClientsQuery(1), refetchInterval: 3000 }).data?.items
  const [before, setBefore] = useState<string[]>()
  if (agents && !before) setBefore(agents.map(({ id }) => id))
  const agent = before && agents?.find(({ id }) => !before.includes(id))
  return (
    <div role="status" className="flex min-h-5 items-center gap-2 text-muted-foreground">
      {agent ? (
        <>
          <CheckCircleIcon weight="fill" className="size-4 text-success" />
          <span className="text-foreground">Connected</span>
          <TextButton
            onClick={() => onPermissions(agent)}
            className="ml-auto underline underline-offset-4 hover:text-foreground"
          >
            Permissions
          </TextButton>
        </>
      ) : (
        <>
          <CircleNotchIcon className="size-4 animate-spin" />
          Waiting for {name} to connect
        </>
      )}
    </div>
  )
}
