"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { refreshNetwork, type scopeOf } from "@/lib/network"
import { acceptShareCode, createShareCode, inspectShareCode } from "@/lib/node-sharing"
import { validNodeId, type Server } from "@/lib/selfhost"
import { CommandBlock } from "@/components/command-block"
import { ErrorMessage } from "@/components/error-reference"
import { PanelSection } from "@/components/panel-section"
import { nextNumber } from "@/components/selfhost/add-dialog"
import { ServerLabelFields } from "@/components/selfhost/server-panel"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"

const Failed = ({ error }: { error: Error | null }) =>
  error && (
    <p className="text-sm text-destructive">
      <ErrorMessage error={error} />
    </p>
  )

/** In a node's panel: a one-use code that adds it to another account. */
export function NodeShare({ scope, server }: { scope: ReturnType<typeof scopeOf>; server: { server_id: string } }) {
  const share = useMutation({ mutationFn: () => createShareCode(scope, server.server_id) })
  return (
    <PanelSection title="Accounts">
      <Button
        variant="outline"
        size="lg"
        className="self-start"
        disabled={share.isPending}
        onClick={() => share.mutate()}
      >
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
              They enter it under Network, Regions: in Add region, or in Add node of a region they have. It works once,
              until <Time iso={share.data.expires_at} />.
            </p>
          </DialogContent>
        </Dialog>
      )}
    </PanelSection>
  )
}

/**
 * Add a node that runs already to this account too, with a code made for it, into a region of this account. Nobody owns a node: every
 * account that has it can make a code.
 */
export function UseSharedNode({
  scope,
  title,
  region,
  servers = [],
  into,
  ready = true,
  close,
  children,
}: {
  scope: ReturnType<typeof scopeOf>
  title: string
  /** This account's region the node goes into, which the name and node ID are suggested from. */
  region: { name: string; node_prefix: string }
  servers?: Server[]
  /** Called once the person said yes to the node: uses the code with the ID of the region it goes into. */
  into: (accept: (region: string) => Promise<unknown>) => Promise<unknown>
  ready?: boolean
  close: () => void
  /** What is asked beside the code. */
  children?: React.ReactNode
}) {
  const queryClient = useQueryClient()
  const [code, setCode] = useState("")
  const [found, setFound] = useState(false)
  // Suggested until typed, as in Add node.
  const [typedName, setName] = useState<string>()
  const [typedId, setId] = useState<string>()
  const suggested = nextNumber(region.node_prefix, servers)
  const name = typedName ?? (region.name && `${region.name} ${suggested}`)
  const id = typedId ?? String(suggested)
  const named = Boolean(name.trim()) && validNodeId(region.node_prefix, id)
  const look = useMutation({
    mutationFn: () => inspectShareCode(scope, code.trim()),
    onSuccess: () => setFound(true),
  })
  const use = useMutation({
    mutationFn: () =>
      into((into) => acceptShareCode(scope, code.trim(), { region: into, node_id: id, name: name.trim() })),
    onSuccess: close,
    onError: () => setFound(false), // back to the fields, where it can be put right
    onSettled: () => refreshNetwork(queryClient),
  })
  const busy = look.isPending || use.isPending
  return (
    <Dialog open onOpenChange={(open) => !open && !busy && close()}>
      <DialogContent className="gap-4 text-sm sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{found ? "Use this node?" : title}</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (found) return use.mutate()
            use.reset()
            look.mutate()
          }}
        >
          {found ? (
            <p>Anyone who can sign in to this node’s machine can read the web traffic of your tunnels on it.</p>
          ) : (
            <>
              {children}
              <Field className="gap-1.5">
                <FieldLabel htmlFor="share-code">Code</FieldLabel>
                <Input
                  id="share-code"
                  autoFocus={!children}
                  autoComplete="off"
                  spellCheck={false}
                  maxLength={64}
                  value={code}
                  onChange={(event) => setCode(event.target.value)}
                />
                <p className="text-xs text-muted-foreground">
                  Any account that has the node can make a code for it, on the node’s page. The code says which node it
                  is: there is nothing to install and no address to enter.
                </p>
              </Field>
              <ServerLabelFields
                nameLabel={children ? "Node name" : undefined}
                name={name}
                id={id}
                prefix={region.node_prefix}
                onName={(value) => {
                  use.reset()
                  setName(value)
                }}
                onId={(value) => {
                  use.reset()
                  setId(value)
                }}
              />
            </>
          )}
          <Failed error={look.error ?? use.error} />
          <DialogFooter>
            <Button type="button" size="lg" variant="outline" disabled={busy} onClick={close}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!code.trim() || !named || !ready || busy}>
              {busy ? (found ? "Using it…" : "Continuing…") : found ? "Use it" : "Continue"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
