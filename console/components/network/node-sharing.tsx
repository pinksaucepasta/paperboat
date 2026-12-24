"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { ApiError, useApiQuery } from "@/lib/api"
import { refreshNetwork, type Server } from "@/lib/network"
import {
  acceptShareCode,
  changeSharedNode,
  createShareCode,
  endNodeUse,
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
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import { PanelSection } from "@/components/services/panel-section"
import { StatusDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"

/** A server that does not have node sharing shows nothing of it. */
const missing = (error: unknown) => error instanceof ApiError && error.code === "not_on_this_server"

const Failed = ({ error }: { error: Error | null }) =>
  error && (
    <p className="text-sm text-destructive">
      <ErrorMessage error={error} />
    </p>
  )

/** In your own node's panel: the other accounts that use it, and a code that lets one more. */
export function NodeUsers({ server }: { server: Server }) {
  const users = useApiQuery(nodeUsersQuery(server.server_id))
  const queryClient = useQueryClient()
  const [ending, setEnding] = useState<{ ref: string; name: string }>()
  const share = useMutation({ mutationFn: () => createShareCode(server.server_id) })
  if (missing(users.error)) return null
  return (
    <PanelSection title="Other accounts">
      {!users.data && users.isError && <LoadError what="who uses it" error={users.error} retry={() => users.refetch()} />}
      {users.data?.map((user) => (
        <div key={user.account_ref} className="flex min-h-8 items-center justify-between gap-4">
          <p className="min-w-0 truncate">
            {user.name}
            <span className="text-muted-foreground">
              , since <Time iso={user.since} />
            </span>
          </p>
          <Button variant="outline" onClick={() => setEnding({ ref: user.account_ref, name: user.name })}>
            End
          </Button>
        </div>
      ))}
      <Button variant="secondary" size="lg" className="self-start" disabled={share.isPending} onClick={() => share.mutate()}>
        Let another account use it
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
              They enter it under Network, Regions. It works once, until <Time iso={share.data.expires_at} />.
            </p>
          </DialogContent>
        </Dialog>
      )}
      {ending && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setEnding(undefined)}
          title={`Stop ${ending.name} using ${server.name}?`}
          description="Their tunnels leave the node at once."
          action="End"
          pending="Ending…"
          mutation={{
            mutationFn: () => endNodeUse(server.server_id, ending.ref),
            onSuccess: () => queryClient.invalidateQueries({ queryKey: nodeUsersQuery(server.server_id).queryKey }),
          }}
        />
      )}
    </PanelSection>
  )
}

/** Nodes that others added and this account uses, with its own switches for each. Personal workspace only. */
export function SharedNodes() {
  const nodes = useApiQuery(sharedNodesQuery)
  const [adding, setAdding] = useState(false)
  if (missing(nodes.error)) return null
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading
        title="Nodes of others"
        action={
          <Button size="lg" variant="outline" onClick={() => setAdding(true)}>
            Use a code
          </Button>
        }
      />
      {!nodes.data && nodes.isError && <LoadError what="shared nodes" error={nodes.error} retry={() => nodes.refetch()} />}
      {nodes.data && nodes.data.length > 0 && (
        <div className="flex flex-col divide-y divide-divider border-y border-divider">
          {nodes.data.map((node) => (
            <SharedRow key={node.server_id} node={node} />
          ))}
        </div>
      )}
      {adding && <UseCode close={() => setAdding(false)} />}
    </section>
  )
}

function SharedRow({ node }: { node: SharedNode }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button type="button" onClick={() => setOpen(true)} className="flex min-h-12 items-center gap-3 text-left text-sm hover:bg-muted/50" data-shared-node={node.server_id}>
        <StatusDot online={node.ready} />
        <span className="min-w-0 flex-1 truncate">
          <span className="font-medium">{node.name}</span>
          <span className="text-muted-foreground">, {node.owner_name}</span>
        </span>
        <span className="hidden truncate text-muted-foreground sm:block">{node.region_name}</span>
        <span className="shrink-0 text-muted-foreground">{[node.tunnels && "Tunnels", node.relay && "Relay"].filter(Boolean).join(", ") || "Off"}</span>
      </button>
      {open && <SharedPanel node={node} close={() => setOpen(false)} />}
    </>
  )
}

/** One node of someone else: your own switches for it, the region's name and stopping. */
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
          {[node.owner_name, node.address, node.version].filter(Boolean).join(" · ")}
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
          Stop using
        </Button>
        <ConfirmAction
          open={leaving}
          onOpenChange={setLeaving}
          title={`Stop using ${node.name}?`}
          description="Your tunnels leave it and your certificates are removed from it."
          action="Stop using"
          pending="Stopping…"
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

function UseCode({ close }: { close: () => void }) {
  const queryClient = useQueryClient()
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
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{offer ? `Use ${offer.node_name}?` : "Use a node with a code"}</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (offer) use.mutate()
            else look.mutate()
          }}
        >
          {offer ? (
            <div className="flex flex-col gap-2 text-sm">
              <p>
                This node belongs to {offer.owner_name}. Whoever runs it can read the web traffic of your tunnels on it.
              </p>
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
      </DialogContent>
    </Dialog>
  )
}
