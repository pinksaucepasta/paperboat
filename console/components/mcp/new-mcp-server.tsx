"use client"

import { PlusIcon } from "@phosphor-icons/react"
import type { Machine } from "@/lib/api"
import { publishCommand, toolNames } from "@/lib/mcp-tools"
import { usePort } from "@/components/tunnels/machine-choice"
import { slug } from "@/components/tunnels/new-tunnel"
import { CommandBlock, OptionalLabel } from "@/components/add-machine-dialog"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useShellState } from "@/lib/use-shell-state"

export function NewMcpServerButton({ machine }: { machine?: Machine }) {
  const [open, setOpen] = useShellState("mcp/new-mcp-server.tsx:open", false)
  return (
    <>
      <Button size="lg" onClick={() => setOpen(true)}>
        <PlusIcon data-icon="inline-start" />
        New MCP server
      </Button>
      {/* Mounted only while open, so each opening starts from a clean form. */}
      {open && <NewMcpServerDialog machine={machine} onClose={() => setOpen(false)} />}
    </>
  )
}

/**
 * Like a tunnel, an MCP server is published on its machine, which proves its identity to the control plane.
 * The dialog builds the exact command to run there; the server then appears in the list.
 */
function NewMcpServerDialog({ machine, onClose }: { machine?: Machine; onClose: () => void }) {
  const [name, setName] = useShellState("mcp/new-mcp-server.tsx:name", "")
  const port = usePort()
  const [path, setPath] = useShellState("mcp/new-mcp-server.tsx:path", "")
  const [team, setTeam] = useShellState("mcp/new-mcp-server.tsx:team", false)
  const [tools, setTools] = useShellState("mcp/new-mcp-server.tsx:tools", "")
  const command = publishCommand({
    name: name.replace(/-+$/, "") || "my-server",
    port: port.value || 3000,
    path: path.trim(),
    team,
    tools: toolNames(tools),
  })

  return (
    <Dialog open onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New MCP server</DialogTitle>
        </DialogHeader>
        <div className="flex flex-col gap-2">
          <CommandBlock command={command} />
          <p className="text-xs text-muted-foreground">
            Run this on {machine ? machine.alias : "the machine"}. The server appears here when it connects.
          </p>
        </div>
        <div className="flex flex-col gap-4 border-t border-divider pt-4">
          <div className="grid grid-cols-[minmax(0,1fr)_6rem] gap-3">
            <Field className="min-w-0 gap-1.5">
              <FieldLabel htmlFor="mcp-name">Name</FieldLabel>
              <Input
                id="mcp-name"
                autoFocus
                placeholder="my-server"
                value={name}
                onChange={(event) => setName(slug(event.target.value))}
                autoComplete="off"
                spellCheck={false}
              />
            </Field>
            <Field className="gap-1.5">
              <FieldLabel htmlFor="mcp-port">Port</FieldLabel>
              <Input
                id="mcp-port"
                inputMode="numeric"
                value={port.text}
                onChange={(event) => port.set(event.target.value)}
                aria-invalid={port.text !== "" && !port.value}
                className="font-mono"
              />
            </Field>
          </div>
          <Field className="gap-1.5">
            <OptionalLabel htmlFor="mcp-path">Path</OptionalLabel>
            <Input
              id="mcp-path"
              placeholder="/mcp"
              value={path}
              onChange={(event) => setPath(event.target.value.replace(/\s/g, ""))}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
          </Field>
          <Field className="gap-1.5">
            <FieldLabel>Who can use it</FieldLabel>
            <ToggleGroup
              value={[team ? "team" : "you"]}
              onValueChange={(value) => value[0] && setTeam(value[0] === "team")}
              variant="outline"
              spacing={0}
              className="w-full"
            >
              <ToggleGroupItem value="you" className="h-8 flex-1 text-sm">
                Only you
              </ToggleGroupItem>
              <ToggleGroupItem value="team" className="h-8 flex-1 text-sm">
                Team members
              </ToggleGroupItem>
            </ToggleGroup>
          </Field>
          <Field className="gap-1.5">
            <OptionalLabel htmlFor="mcp-tools">Allowed tools</OptionalLabel>
            <Input
              id="mcp-tools"
              placeholder="search, read_file"
              value={tools}
              onChange={(event) => setTools(event.target.value)}
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
            <p className="text-xs text-muted-foreground">Leave empty to allow every tool.</p>
          </Field>
        </div>
      </DialogContent>
    </Dialog>
  )
}
