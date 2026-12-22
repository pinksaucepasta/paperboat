"use client"

import { ArrowLeftIcon, ChatCircleIcon, CodeIcon, DesktopIcon, TerminalWindowIcon } from "@phosphor-icons/react"
import { clientConfigQuery, useApiQuery } from "@/lib/api"
import { cn } from "@/lib/utils"
import { mcpEndpoint, setups, type Setup } from "@/lib/mcp-agents"
import { CommandBlock } from "@/components/add-machine-dialog"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Skeleton } from "@/components/ui/skeleton"
import { useState } from "react"
import type { Icon } from "@phosphor-icons/react/lib"

const icons: Record<string, Icon> = {
  "claude-code": TerminalWindowIcon,
  codex: TerminalWindowIcon,
  "claude-desktop": DesktopIcon,
  chatgpt: ChatCircleIcon,
  cursor: CodeIcon,
  vscode: CodeIcon,
}

/** The hosted address's setups, once the server's own address is known. */
function useSetups() {
  const issuer = useApiQuery(clientConfigQuery).data?.issuer
  return issuer ? setups(mcpEndpoint(issuer)) : undefined
}

/** One tile per client; choosing one opens its steps. Shown inline on an empty page and inside the Connect dialog. */
export function ConnectTiles({ onChoose }: { onChoose: (id: string) => void }) {
  const all = useSetups()
  if (!all) {
    return (
      <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
        {Array.from({ length: 7 }, (_, index) => (
          <Skeleton key={index} className="h-14 rounded-lg" />
        ))}
      </div>
    )
  }
  return (
    <ul className="grid grid-cols-2 gap-2 sm:grid-cols-3">
      {all.map((setup) => {
        const ClientIcon = icons[setup.id] ?? CodeIcon
        return (
          <li key={setup.id}>
            <button
              type="button"
              onClick={() => onChoose(setup.id)}
              data-connect={setup.id}
              className="surface flex min-h-14 w-full items-center gap-3 rounded-lg px-3.5 py-2 text-left text-sm outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/30"
            >
              <ClientIcon className="size-5 shrink-0 text-muted-foreground" />
              <span className="min-w-0">{setup.title}</span>
            </button>
          </li>
        )
      })}
    </ul>
  )
}

/**
 * Connect an agent: pick a client, then its numbered steps with the address or command to copy, and the
 * `pb mcp install` option for clients that can run on your computer. `initial` opens straight on one client.
 */
export function ConnectAgent({ initial, onClose }: { initial?: string; onClose: () => void }) {
  const [id, setId] = useState(initial)
  const all = useSetups()
  const setup = all?.find((entry) => entry.id === id)
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{setup ? `Connect ${setup.id === "other" ? "another agent" : setup.title}` : "Connect an agent"}</DialogTitle>
        </DialogHeader>
        {setup ? (
          <Steps setup={setup} onBack={() => setId(undefined)} />
        ) : (
          <ConnectTiles onChoose={setId} />
        )}
      </DialogContent>
    </Dialog>
  )
}

function Steps({ setup, onBack }: { setup: Setup; onBack: () => void }) {
  return (
    <div className="flex min-w-0 flex-col gap-4 text-sm" data-setup={setup.id}>
      {setup.local && (
        <div className="flex flex-col gap-2 border-b border-divider pb-4">
          <span>
            <span className="font-medium">With pb</span>{" "}
            <span className="text-muted-foreground">also runs commands and reads files</span>
          </span>
          <CommandBlock command={setup.local} />
          {setup.localNote && <span className="text-muted-foreground">{setup.localNote}</span>}
        </div>
      )}
      {setup.local && <span className="font-medium">Without pb</span>}
      <ol className={cn("flex flex-col gap-3", setup.steps.length > 1 && "list-decimal pl-5 marker:text-muted-foreground")}>
        {setup.steps.map((step) => (
          <li key={step.text} className={cn(setup.steps.length > 1 && "pl-1")}>
            <div className="flex min-w-0 flex-col gap-2">
              <span>{step.text}</span>
              {step.copy && <CommandBlock command={step.copy.code} label={`Copy ${step.copy.label.toLowerCase()}`} />}
            </div>
          </li>
        ))}
      </ol>
      {setup.note && <p className="text-muted-foreground">{setup.note}</p>}
      <div className="flex items-center justify-between">
        <Button variant="ghost" className="px-0 text-muted-foreground" onClick={onBack}>
          <ArrowLeftIcon data-icon="inline-start" />
          All agents
        </Button>
        <a className="text-muted-foreground underline underline-offset-4 hover:text-foreground" href={setup.docs} target="_blank" rel="noreferrer">
          Docs
        </a>
      </div>
    </div>
  )
}
