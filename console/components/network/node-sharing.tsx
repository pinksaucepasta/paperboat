"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { ApiError, useApiQuery } from "@/lib/api"
import { refreshNetwork, type Region, type Server } from "@/lib/network"
import {
  acceptShareCode,
  changeSharedNode,
  createShareCode,
  inspectShareCode,
  nodeUsersQuery,
  sharedNodesQuery,
  stopUsingNode,
  type SharedNode,
  type ShareOffer,
} from "@/lib/node-sharing"
import { CommandBlock } from "@/components/command-block"
import { ErrorMessage } from "@/components/error-reference"
import { ConfirmAction } from "@/components/list-toolbar"
import { PanelSection } from "@/components/services/panel-section"
import { StatusDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"

/** A server that does not have node sharing shows nothing of it. */
const missing = (error: unknown) => error instanceof ApiError && error.code === "not_on_this_server"

const Failed = ({ error }: { error: Error | null }) =>
  error && (
    <p className="text-sm text-destructive">
      <ErrorMessage error={error} />
    </p>
  )

/** In your own node's panel: a one-use code that adds it to another account. */
export function NodeShare({ server }: { server: Server }) {
  // Asked only to learn whether the server shares nodes at all.
  const users = useApiQuery(nodeUsersQuery(server.server_id))
  const share = useMutation({ mutationFn: () => createShareCode(server.server_id) })
  if (missing(users.error)) return null
  return (
    <PanelSection title="Accounts">
      <Button variant="secondary" size="lg" className="self-start" disabled={share.isPending} onClick={() => share.mutate()}>
        Add to another account
      </Button>
      <Failed error={share.error} />
      {share.data && (
        <Dialog open onOpenChange={(open) => !open && share.reset()}>
          <DialogContent className="gap-4 sm:max-w-sm">
            <DialogHeader>
              <DialogTitle>Code for one account</DialogTitle>
            </DialogHeader>
            <CommandBlock command={share.data.code} label="Copy the code" />
            <p className="text-sm text-muted-foreground">
              It is entered under Network, Regions, Add node. It works once, until <Time iso={share.data.expires_at} />.
            </p>
          </DialogContent>
        </Dialog>
      )}
    </PanelSection>
  )
}

/** The nodes of this region that this account added by code, each a row like its other servers. Personal workspace only. */
export function AddedNodes({ nodes }: { nodes: SharedNode[] }) {
  return (
    <div className="flex flex-col divide-y divide-divider border-b border-divider">
      {nodes.map((node) => (
        <AddedRow key={node.server_id} node={node} />
      ))}
    </div>
  )
}

function AddedRow({ node }: { node: SharedNode }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button type="button" onClick={() => setOpen(true)} className="flex min-h-12 items-center gap-3 px-3 text-left text-sm hover:bg-muted/50" data-shared-node={node.server_id}>
        <StatusDot online={node.ready} />
        <span className="min-w-0 flex-1 truncate font-medium">{node.name}</span>
        <span className="shrink-0 text-muted-foreground">{[node.tunnels && "Tunnels", node.relay && "Relay"].filter(Boolean).join(", ") || "Off"}</span>
      </button>
      {open && <SharedPanel node={node} close={() => setOpen(false)} />}
    </>
  )
}

/** A node added by code: this account's switches for it, the region's name and removing it from this account. */
function SharedPanel({ node, close }: { node: SharedNode; close: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState(node.region_name)
  const [leaving, setLeaving] = useState(false)
  const changed = async () => {
    await refreshNetwork(queryClient)
    await queryClient.invalidateQueries({ queryKey: sharedNodesQuery.queryKey })
  }
  const change = useMutation({ mutationFn: (next: Parameters<typeof changeSharedNode>[1]) => changeSharedNode(node.server_id, next), onSuccess: changed })
  const toggle = (kind: "tunnels" | "relay", label: string) => (
    <label className="flex items-center justify-between gap-4">
      {label}
      <Switch checked={node[kind]} disabled={change.isPending} onCheckedChange={(on) => change.mutate({ [kind]: on })} />
    </label>
  )
  return (
    <Dialog open onOpenChange={(next) => !next && close()}>
      <DialogContent className="gap-4 text-sm sm:max-w-sm">
        <DialogHeader>
          <DialogTitle className="wrap-anywhere">{node.name}</DialogTitle>
        </DialogHeader>
        <p className="wrap-anywhere text-muted-foreground">
          {[node.address, node.version].filter(Boolean).join(" · ")}
        </p>
        {toggle("tunnels", "Tunnels")}
        {toggle("relay", "Relay")}
        <form
          className="flex items-end gap-2"
          onSubmit={(event) => {
            event.preventDefault()
            if (name.trim()) change.mutate({ region_name: name.trim() })
          }}
        >
          <Field className="min-w-0 flex-1 gap-1.5">
            <FieldLabel htmlFor="shared-region">Region name</FieldLabel>
            <Input id="shared-region" maxLength={80} value={name} onChange={(event) => setName(event.target.value)} />
          </Field>
          <Button type="submit" variant="outline" disabled={!name.trim() || name.trim() === node.region_name || change.isPending}>
            Save
          </Button>
        </form>
        <Failed error={change.error} />
        <Button variant="outline" size="lg" className="self-start" onClick={() => setLeaving(true)}>
          Remove
        </Button>
        <ConfirmAction
          open={leaving}
          onOpenChange={setLeaving}
          title={`Remove ${node.name}?`}
          description="Your tunnels leave it and your certificates are removed from it."
          action="Remove"
          pending="Removing…"
          mutation={{
            mutationFn: () => stopUsingNode(node.server_id),
            onSuccess: async () => {
              close()
              await changed()
            },
          }}
        />
      </DialogContent>
    </Dialog>
  )
}

/** Add node: the install line for a new machine, or (personal workspace) the code of a node that exists. */
export function AddNode({
  regions,
  codes,
  onMachine,
  onRegion,
  close,
}: {
  regions: Region[]
  codes: boolean
  onMachine: (region: Region) => void
  onRegion: () => void
  close: () => void
}) {
  const queryClient = useQueryClient()
  const [way, setWay] = useState<"machine" | "code">("machine")
  const [code, setCode] = useState("")
  const [offer, setOffer] = useState<ShareOffer>()
  const look = useMutation({ mutationFn: () => inspectShareCode(code.trim()), onSuccess: setOffer })
  const use = useMutation({
    mutationFn: () => acceptShareCode(code.trim()),
    onSuccess: async () => {
      await refreshNetwork(queryClient)
      await queryClient.invalidateQueries({ queryKey: sharedNodesQuery.queryKey })
      close()
    },
  })
  const busy = look.isPending || use.isPending
  return (
    <Dialog open onOpenChange={(open) => !open && !busy && close()}>
      <DialogContent className="gap-4 text-sm sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{offer ? `Use ${offer.node_name}?` : "Add node"}</DialogTitle>
        </DialogHeader>
        {codes && !offer && (
          <ToggleGroup value={[way]} onValueChange={(next) => next[0] && setWay(next[0] as "machine" | "code")} variant="segmented">
            <ToggleGroupItem value="machine">New machine</ToggleGroupItem>
            <ToggleGroupItem value="code">Code</ToggleGroupItem>
          </ToggleGroup>
        )}
        {way === "machine" ? (
          <div className="flex flex-col gap-2">
            <p className="text-muted-foreground">{regions.length ? "In which region?" : "Make a region first, then add the machine to it."}</p>
            {regions.map((region) => (
              <Button key={region.id} variant="outline" size="lg" className="justify-start" onClick={() => onMachine(region)}>
                {region.name}
              </Button>
            ))}
            <Button variant="secondary" size="lg" className="self-start" onClick={onRegion}>
              New region
            </Button>
          </div>
        ) : (
          <form
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (offer) use.mutate()
              else look.mutate()
            }}
          >
            {offer ? (
              <div className="flex flex-col gap-2">
                <p>Whoever runs this node can read the web traffic of your tunnels on it.</p>
                {offer.region_in_use && <p>You already have the region {offer.region}. The two will back each other up.</p>}
              </div>
            ) : (
              <Field className="gap-1.5">
                <FieldLabel htmlFor="share-code">Code</FieldLabel>
                <Input id="share-code" autoFocus autoComplete="off" spellCheck={false} maxLength={64} value={code} onChange={(event) => setCode(event.target.value)} />
              </Field>
            )}
            <Failed error={look.error ?? use.error} />
            <DialogFooter>
              <Button type="button" size="lg" variant="outline" disabled={busy} onClick={close}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={!code.trim() || busy}>
                {offer ? "Use it" : "Continue"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}
