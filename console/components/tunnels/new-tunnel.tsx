"use client"

import { PlusIcon } from "@phosphor-icons/react"
import { useWorkspace, type Machine } from "@/lib/api"
import { usePort } from "@/components/tunnels/machine-choice"
import { CommandBlock } from "@/components/add-machine-dialog"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { NewTerminalButton } from "@/components/terminal/new-terminal"
import { AudienceChoice, useBrowserGated, type Mode } from "@/components/tunnels/free-browser-gate"
import { useShellState } from "@/lib/use-shell-state"

/** A tunnel name is kept to lowercase letters, digits and dashes, so it reads well in its address. */
const slug = (value: string) =>
  value
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/^-+/, "")
    .slice(0, 63)

export function NewTunnelButton({ machine }: { machine?: Machine }) {
  const [open, setOpen] = useShellState("tunnels/new-tunnel.tsx:open", false)
  return (
    <>
      <Button size="lg" onClick={() => setOpen(true)}>
        <PlusIcon data-icon="inline-start" />
        New tunnel
      </Button>
      {/* Mounted only while open, so each opening starts from a clean form. */}
      {open && <NewTunnelDialog machine={machine} onClose={() => setOpen(false)} />}
    </>
  )
}

/**
 * A tunnel is created on its machine: its Paperboat service holds the tunnel's runtime connection and proves the
 * machine's identity, which the control plane requires. The dialog builds the exact command to run
 * there; the tunnel then appears in the list. Hostnames and your own domains are added on its page.
 */
export function NewTunnelDialog({ machine, onClose }: { machine?: Machine; onClose: () => void }) {
  const workspace = useWorkspace()
  const gated = useBrowserGated()
  const [name, setName] = useShellState("tunnels/new-tunnel.tsx:name", "")
  const port = usePort()
  const [chosenAccess, setAccess] = useShellState<Mode | undefined>("tunnels/new-tunnel.tsx:access", undefined)
  const defaultAccess = workspace?.default_access.tunnels ?? "private"
  const access = chosenAccess ?? defaultAccess
  const nameValue = name.replace(/-+$/, "") || "my-app"
  const command = [
    `pb tunnel create ${nameValue} --port ${port.value || "3000"}`,
    // Left alone, the machine's pb takes the workspace's default itself.
    chosenAccess && `--${chosenAccess}`,
    workspace?.kind === "team" && `--workspace ${workspace.id}`,
  ]
    .filter(Boolean)
    .join(" ")

  return (
    <Dialog open onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New tunnel</DialogTitle>
        </DialogHeader>
        <div className="flex flex-col gap-2">
          <CommandBlock command={command} />
          <div className="flex items-center justify-between gap-3">
            <p className="text-xs text-muted-foreground">
              Run this on {machine ? machine.alias : "the machine"}. The tunnel appears here when it connects.
            </p>
            <NewTerminalButton machine={machine} variant="secondary" />
          </div>
        </div>
        <div className="flex flex-col gap-4 border-t border-divider pt-4">
          <div className="grid grid-cols-[minmax(0,1fr)_6rem] gap-3">
            <Field className="min-w-0 gap-1.5">
              <FieldLabel htmlFor="tunnel-name">Name</FieldLabel>
              <Input
                id="tunnel-name"
                autoFocus
                placeholder="my-app"
                value={name}
                onChange={(event) => setName(slug(event.target.value))}
                autoComplete="off"
                spellCheck={false}
              />
            </Field>
            <Field className="gap-1.5">
              <FieldLabel htmlFor="tunnel-port">Port</FieldLabel>
              <Input
                id="tunnel-port"
                inputMode="numeric"
                value={port.text}
                onChange={(event) => port.set(event.target.value)}
                aria-invalid={port.text !== "" && !port.value}
                className="font-mono"
              />
            </Field>
          </div>
          <div className="text-sm">
            <AudienceChoice name="new-tunnel" value={access} gated={gated} onChange={setAccess} team={defaultAccess === "team"} />
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}
