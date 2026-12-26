"use client"

import { PlusIcon, RobotIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { useApiQuery } from "@/lib/api"
import {
  accessText,
  agentName,
  agentWithHost,
  disconnectMcpClient,
  duplicateAgentIds,
  mcpClientsQuery,
  newlyGranted,
  setMcpClientToolsets,
  toolsetsFor,
  type McpClient,
} from "@/lib/mcp-agents"
import { queryKeys } from "@/lib/query-keys"
import { ConnectAgent, ConnectTiles } from "@/components/access/agent-connect"
import { CopyText } from "@/components/copy-button"
import { ErrorMessage } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import { ListSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/alert-dialog"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Label } from "@/components/label"

/** The dialog scrolls; its buttons stay at the bottom edge. */
const pinned = "sticky -bottom-4 z-10 -mx-4 -mb-4 border-t border-divider bg-popover p-4"

/** Settings → AI agents: the agents connected to your account, what each may change, and how to connect another. */
export function Agents() {
  const clients = useApiQuery(mcpClientsQuery)
  // `connect` is open when set; its value is the client the dialog starts on, "" for the list of clients.
  const [connect, setConnect] = useState<string>()
  const [editing, setEditing] = useState<McpClient | null>(null)
  const [disconnecting, setDisconnecting] = useState<McpClient | null>(null)
  const list = clients.data?.clients ?? []
  const duplicates = duplicateAgentIds(list)
  const connectButton = (
    <Button size="lg" onClick={() => setConnect("")}>
      <PlusIcon data-icon="inline-start" />
      Connect an agent
    </Button>
  )
  return (
    <div className="flex flex-col gap-6">
      <section className="flex flex-col gap-3">
        <SectionHeading
          title="Connected agents"
          action={!clients.isError && list.length > 0 ? connectButton : undefined}
        />
        <p className="text-sm text-muted-foreground">
          Agents you connect can read your account. They can change something, or read your activity, only where you
          allow it.
        </p>
        {clients.isError ? (
          <LoadError what="your agents" error={clients.error} retry={() => clients.refetch()} />
        ) : clients.isPending ? (
          <ListSkeleton rows={3} rowClassName="min-h-[4.5rem]" detail="w-[36rem]" action />
        ) : list.length === 0 ? (
          <Empty className="py-12">
            <EmptyHeader>
              <EmptyMedia variant="icon">
                <RobotIcon />
              </EmptyMedia>
              <EmptyTitle>No agents connected</EmptyTitle>
              <EmptyDescription>Pick one to see how to connect it.</EmptyDescription>
            </EmptyHeader>
            <div className="w-full max-w-xl text-left">
              <ConnectTiles onChoose={setConnect} />
            </div>
          </Empty>
        ) : (
          <ul className="flex flex-col border-t border-divider">
            {list.map((client) => (
              <AgentRow
                key={client.id}
                client={client}
                duplicate={duplicates.has(client.id)}
                onPermissions={() => setEditing(client)}
                onDisconnect={() => setDisconnecting(client)}
              />
            ))}
          </ul>
        )}
      </section>
      {connect !== undefined && <ConnectAgent initial={connect || undefined} onClose={() => setConnect(undefined)} />}
      {editing && (
        <Permissions client={editing} duplicate={duplicates.has(editing.id)} onClose={() => setEditing(null)} />
      )}
      {disconnecting && (
        <Disconnect
          client={disconnecting}
          duplicate={duplicates.has(disconnecting.id)}
          onClose={() => setDisconnecting(null)}
        />
      )}
    </div>
  )
}

function AgentRow({
  client,
  duplicate,
  onPermissions,
  onDisconnect,
}: {
  client: McpClient
  duplicate: boolean
  onPermissions: () => void
  onDisconnect: () => void
}) {
  const label = agentWithHost(client, duplicate)
  const actionName = duplicate ? label : agentName(client)
  return (
    <li
      className="flex min-h-[4.5rem] flex-wrap items-center gap-3 border-b border-divider py-3 text-sm"
      data-agent={client.id}
    >
      <span className="min-w-0 flex-1">
        <span className="block truncate font-medium" title={client.client_id}>
          {label}
        </span>
        <span className="block">{accessText(client)}</span>
        <span className="block text-muted-foreground">
          Connected <Time iso={client.connected_at} /> ·{" "}
          {client.last_used_at ? (
            <>
              used <Time iso={client.last_used_at} relative />
            </>
          ) : (
            "never used"
          )}
        </span>
      </span>
      <span className="flex gap-2">
        <Button variant="outline" onClick={onPermissions} aria-label={`Permissions of ${actionName}`}>
          Permissions
        </Button>
        <Button variant="outline" onClick={onDisconnect} aria-label={`Disconnect ${actionName}`}>
          Disconnect
        </Button>
      </span>
    </li>
  )
}

/** Each toolset with what it allows, all unticked for a new agent. Granting something new asks once more before saving. */
function Permissions({
  client,
  duplicate,
  onClose,
}: {
  client: McpClient
  duplicate: boolean
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const [held, setHeld] = useState<string[]>(client.write_toolsets)
  const [confirming, setConfirming] = useState(false)
  const name = agentWithHost(client, duplicate)
  const sets = toolsetsFor(client)
  const gained = newlyGranted(client.write_toolsets, held)
  const changed = held.length !== client.write_toolsets.length || gained.length > 0
  const save = useMutation({
    mutationFn: () => setMcpClientToolsets(client.id, held),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.mcpClients })
      onClose()
    },
  })
  const error = save.isError && (
    <p className="text-sm text-destructive">
      <ErrorMessage error={save.error} />
    </p>
  )
  return (
    <Dialog open onOpenChange={(open) => !open && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{confirming ? `Allow ${name} this too?` : `Permissions for ${name}`}</DialogTitle>
        </DialogHeader>
        {confirming ? (
          <>
            <ul className="flex flex-col gap-2 text-sm">
              {sets
                .filter((set) => gained.includes(set.id))
                .map((set) => (
                  <li key={set.id}>
                    <span className="font-medium">{set.title}</span>
                    <span className="block text-muted-foreground">{set.allows}</span>
                  </li>
                ))}
            </ul>
            <p className="text-sm text-muted-foreground">You can take this back here at any time.</p>
            {error}
            <DialogFooter className={pinned}>
              <Button variant="outline" size="lg" disabled={save.isPending} onClick={() => setConfirming(false)}>
                Back
              </Button>
              <Button size="lg" disabled={save.isPending} onClick={() => save.mutate()}>
                {save.isPending ? "Saving…" : "Allow"}
              </Button>
            </DialogFooter>
          </>
        ) : (
          <>
            <fieldset className="flex flex-col gap-1" disabled={save.isPending}>
              <legend className="sr-only">What {name} may do</legend>
              {sets.map((set) => (
                <Label key={set.id} className="flex min-h-11 cursor-pointer items-start gap-3 py-1.5 text-sm">
                  <Checkbox
                    className="mt-0.5"
                    checked={held.includes(set.id)}
                    onCheckedChange={(on) =>
                      setHeld(on ? [...held.filter((id) => id !== set.id), set.id] : held.filter((id) => id !== set.id))
                    }
                  />
                  <span className="min-w-0">
                    <span className="block font-medium">{set.title}</span>
                    <span className="block text-muted-foreground">{set.allows}</span>
                  </span>
                </Label>
              ))}
            </fieldset>
            <div className="flex flex-col gap-2 border-t border-divider pt-4 text-sm text-muted-foreground">
              <p>
                Reading your machines, tunnels and teams needs no permission here. Commands, terminals, files and ENV
                values are never available to a hosted agent.
              </p>
              <CopyText value={client.client_id} className="font-mono text-code" />
            </div>
            {error}
            <DialogFooter className={pinned}>
              <Button variant="outline" size="lg" onClick={onClose} disabled={save.isPending}>
                Cancel
              </Button>
              <Button
                size="lg"
                disabled={!changed || save.isPending}
                onClick={() => (gained.length ? setConfirming(true) : save.mutate())}
              >
                {save.isPending ? "Saving…" : "Save"}
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

function Disconnect({
  client,
  duplicate,
  onClose,
}: {
  client: McpClient
  duplicate: boolean
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const disconnect = useMutation({
    mutationFn: () => disconnectMcpClient(client.id),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: queryKeys.mcpClients })
      onClose()
    },
  })
  return (
    <AlertDialog open onOpenChange={(open) => !open && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Disconnect {agentWithHost(client, duplicate)}?</AlertDialogTitle>
        </AlertDialogHeader>
        <p className="text-sm text-muted-foreground">
          Its next call is refused. To use Paperboat again, connect it again; it starts as Read only.
        </p>
        {disconnect.isError && (
          <p className="text-sm text-destructive">
            <ErrorMessage error={disconnect.error} />
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={disconnect.isPending}>Cancel</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            disabled={disconnect.isPending}
            onClick={(event) => {
              event.preventDefault()
              disconnect.mutate()
            }}
          >
            {disconnect.isPending ? "Disconnecting…" : "Disconnect"}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
