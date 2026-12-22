"use client"

import { ArrowLeftIcon, ChatCircleIcon, CodeIcon, DesktopIcon, TerminalWindowIcon } from "@phosphor-icons/react"
import { clientConfigQuery, useApiQuery } from "@/lib/api"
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
          <DialogTitle>{setup ? `Connect ${setup.title}` : "Connect an agent"}</DialogTitle>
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
          <span className="font-medium">With pb on this computer</span>
          <CommandBlock command={setup.local} />
          <span className="text-muted-foreground">
            It can also run commands and read files on your machines. {setup.localNote}
          </span>
        </div>
      )}
      {setup.local && <span className="font-medium">Without pb</span>}
      <ol className="flex list-decimal flex-col gap-3 pl-5 marker:text-muted-foreground">
        {setup.steps.map((step) => (
          <li key={step.text} className="pl-1">
            <div className="flex min-w-0 flex-col gap-2">
              <span>{step.text}</span>
              {step.copy && (
                <div className="flex min-w-0 flex-col gap-1.5">
                  {step.copy.label && <span className="text-xs text-muted-foreground">{step.copy.label}</span>}
                  <CommandBlock command={step.copy.code} label={`Copy ${step.copy.label?.toLowerCase() ?? "command"}`} />
                </div>
              )}
            </div>
          </li>
        ))}
      </ol>
      {setup.seeDocs && (
        <p className="text-muted-foreground">
          {setup.seeDocs}{" "}
          <a className="underline underline-offset-4 hover:text-foreground" href={setup.docs} target="_blank" rel="noreferrer">
            See {setup.title}’s docs
          </a>
          .
        </p>
      )}
      <Button variant="ghost" className="self-start px-0 text-muted-foreground" onClick={onBack}>
        <ArrowLeftIcon data-icon="inline-start" />
        All agents
      </Button>
    </div>
  )
}
