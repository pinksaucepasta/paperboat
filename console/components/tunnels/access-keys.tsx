"use client"

import { TrashIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { useApiQuery } from "@/lib/api"
import {
  accessKeysQuery,
  createAccessKey,
  deleteAccessKey,
  isWebAddress,
  type AccessKey,
  type Preview,
  type Tunnel,
} from "@/lib/tunnels"
import { CommandBlock } from "@/components/add-machine-dialog"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { SecretOnce } from "@/components/secret-once"
import { Section } from "@/components/section"
import { Time } from "@/components/time"
import { linkAudience } from "@/components/tunnels/free-browser-gate"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"

/** The keys scripts and webhooks open a web link with. A link open to anyone needs none, so it shows only the ones it has. */
export function AccessKeys({ link }: { link: Tunnel | Preview }) {
  const kind = link.kind === "tunnel" ? "tunnel" : "preview"
  const address = (link.kind === "tunnel" ? link.stable_endpoint : link.endpoint) ?? ""
  if (!isWebAddress(address)) return null
  return (
    <Keys kind={kind} id={link.id} address={address.replace(/\/$/, "")} open={linkAudience(link) === "anyone"} />
  )
}

type Target = { kind: "tunnel" | "preview"; id: string }

function Keys({ kind, id, address, open }: Target & { address: string; open: boolean }) {
  const query = useApiQuery(accessKeysQuery(kind, id))
  const [creating, setCreating] = useState(false)
  const [deleting, setDeleting] = useState<AccessKey | null>(null)
  if (open && !query.data?.items.length) return null
  const loading = (
    <div className="flex h-12 items-center border-b border-divider">
      <Skeleton className="h-4 w-48" />
    </div>
  )
  return (
    <Section
      title="Access keys"
      action={
        !open && (
          <Button size="lg" variant="secondary" onClick={() => setCreating(true)} disabled={!query.data}>
            Create key
          </Button>
        )
      }
    >
      <p className="border-b border-divider py-3 text-sm text-muted-foreground">
        {open ? "Not needed while anyone can open it." : "For scripts and webhooks that can’t sign in."}
      </p>
      {query.data
        ? query.data.items.map((key) => (
            <div
              key={key.id}
              className="flex min-h-12 items-center gap-3 border-b border-divider text-sm"
              data-access-key={key.id}
            >
              <span className="min-w-0 flex-1 truncate">{key.name}</span>
              <span className="shrink-0 text-muted-foreground">
                {key.stopped ? (
                  "Stopped: its creator lost access"
                ) : key.last_used_at ? (
                  <>
                    Used <Time iso={key.last_used_at} relative />
                  </>
                ) : (
                  "Never used"
                )}
              </span>
              <Button
                variant="ghost"
                size="icon"
                aria-label={`Delete ${key.name}`}
                onClick={() => setDeleting(key)}
              >
                <TrashIcon />
              </Button>
            </div>
          ))
        : query.isError
          ? <LoadError what="the access keys" error={query.error} retry={() => query.refetch()} instead={loading} />
          : loading}
      {creating && <CreateKey kind={kind} id={id} address={address} onClose={() => setCreating(false)} />}
      <DeleteKey kind={kind} id={id} accessKey={deleting} onClose={() => setDeleting(null)} />
    </Section>
  )
}

function CreateKey({ kind, id, address, onClose }: Target & { address: string; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState("")
  const create = useMutation({
    mutationFn: () => createAccessKey(kind, id, name.trim()),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: accessKeysQuery(kind, id).queryKey }),
  })
  const secret = create.data?.secret
  return (
    // Once the key is shown, only Done closes it: a stray click outside would lose the key.
    <Dialog open onOpenChange={(next) => !next && !create.isPending && !secret && onClose()}>
      <DialogContent className="gap-4 sm:max-w-lg" showCloseButton={!secret}>
        <DialogHeader>
          <DialogTitle>{secret ? create.data?.name : "Create access key"}</DialogTitle>
        </DialogHeader>
        {secret ? (
          <div className="flex min-w-0 flex-col gap-4">
            <SecretOnce secret={secret} label="Copy key" />
            <div className="flex min-w-0 flex-col gap-1.5">
              <span className="text-sm text-muted-foreground">In a script</span>
              <CommandBlock command={`curl -H "Paperboat-Access-Token: ${secret}" ${address}`} />
            </div>
            <div className="flex min-w-0 flex-col gap-1.5">
              <span className="text-sm text-muted-foreground">As a webhook link</span>
              <CommandBlock command={`${address}/?paperboat-access-token=${secret}`} label="Copy link" />
            </div>
            <DialogFooter>
              <Button size="lg" onClick={onClose}>
                Done
              </Button>
            </DialogFooter>
          </div>
        ) : (
          <form
            className="flex min-w-0 flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (name.trim()) create.mutate()
            }}
          >
            <Field data-invalid={create.isError} className="gap-1.5">
              <FieldLabel htmlFor="access-key-name">Name</FieldLabel>
              <Input
                id="access-key-name"
                autoFocus
                value={name}
                maxLength={64}
                placeholder="What will use it, such as deploy hook"
                onChange={(event) => setName(event.target.value)}
                aria-invalid={create.isError}
                autoComplete="off"
              />
              {create.isError && (
                <FieldError>
                  <ErrorMessage error={create.error} />
                </FieldError>
              )}
            </Field>
            <DialogFooter>
              <Button type="button" variant="secondary" size="lg" onClick={onClose} disabled={create.isPending}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={!name.trim() || create.isPending}>
                {create.isPending ? "Creating…" : "Create key"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}

function DeleteKey({ kind, id, accessKey, onClose }: Target & { accessKey: AccessKey | null; onClose: () => void }) {
  const queryClient = useQueryClient()
  const remove = useMutation({
    mutationFn: (key: string) => deleteAccessKey(kind, id, key),
    onSettled: () => queryClient.invalidateQueries({ queryKey: accessKeysQuery(kind, id).queryKey }),
    onError: (error) => errorToast("Couldn’t delete the key", error),
  })
  return (
    <AlertDialog open={accessKey !== null} onOpenChange={(next) => !next && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Delete {accessKey?.name}?</AlertDialogTitle>
          <AlertDialogDescription>Scripts and webhooks that use it stop working.</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Cancel</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            onClick={() => {
              if (accessKey) remove.mutate(accessKey.id)
              onClose()
            }}
          >
            Delete
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
