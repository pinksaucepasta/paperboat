"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { refreshNetwork, type scopeOf } from "@/lib/network"
import { acceptShareCode, createShareCode, inspectShareCode, type ShareOffer } from "@/lib/node-sharing"
import { CommandBlock } from "@/components/command-block"
import { ErrorMessage } from "@/components/error-reference"
import { PanelSection } from "@/components/panel-section"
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
              It is entered under Network, Regions, Use a shared node. It works once, until{" "}
              <Time iso={share.data.expires_at} />.
            </p>
          </DialogContent>
        </Dialog>
      )}
    </PanelSection>
  )
}

/** Add a node that runs already to this account too, with a code made for it. Nobody owns a node: every account that has it can make one. */
export function UseSharedNode({ scope, close }: { scope: ReturnType<typeof scopeOf>; close: () => void }) {
  const queryClient = useQueryClient()
  const [code, setCode] = useState("")
  const [offer, setOffer] = useState<ShareOffer>()
  const look = useMutation({ mutationFn: () => inspectShareCode(scope, code.trim()), onSuccess: setOffer })
  const use = useMutation({
    mutationFn: () => acceptShareCode(scope, code.trim()),
    onSuccess: async () => {
      await refreshNetwork(queryClient)
      close()
    },
  })
  const busy = look.isPending || use.isPending
  return (
    <Dialog open onOpenChange={(open) => !open && !busy && close()}>
      <DialogContent className="gap-4 text-sm sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{offer ? `Use ${offer.node_name}?` : "Use a shared node"}</DialogTitle>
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
            <div className="flex flex-col gap-2">
              <p>Anyone who can sign in to this node’s machine can read the web traffic of your tunnels on it.</p>
              {offer.region_in_use && (
                <p>You already have the region {offer.region}. The two will back each other up.</p>
              )}
            </div>
          ) : (
            <Field className="gap-1.5">
              <FieldLabel htmlFor="share-code">Code</FieldLabel>
              <Input
                id="share-code"
                autoFocus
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
          )}
          <Failed error={look.error ?? use.error} />
          <DialogFooter>
            <Button type="button" size="lg" variant="outline" disabled={busy} onClick={close}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!code.trim() || busy}>
              {busy ? (offer ? "Using it…" : "Continuing…") : offer ? "Use it" : "Continue"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
