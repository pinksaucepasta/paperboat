"use client"

import { PlusIcon, TrashIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { ApiError, useApiQuery } from "@/lib/api"
import {
  accessKeysQuery,
  createAccessKey,
  deleteAccessKey,
  isWebAddress,
  type AccessKey,
  type Tunnel,
} from "@/lib/tunnels"
import { CommandBlock } from "@/components/command-block"
import { ErrorMessage, errorToast } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { OneTimeSecret } from "@/components/one-time-secret"
import { Section } from "@/components/section"
import { Time } from "@/components/time"
import { choicesOf, linkAudience } from "@/components/tunnels/free-browser-gate"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/alert-dialog"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { TextSkeleton } from "@/components/skeletons"
import { useCount } from "@/lib/last-count"

/** The keys scripts and webhooks open a web link with. A link open to anyone needs none, so it shows only the ones it has. */
export function AccessKeys({ link }: { link: Tunnel }) {
  const address = link.stable_endpoint
  if (!isWebAddress(address) || !choicesOf(link).people) return null
  return <Keys id={link.id} address={address.replace(/\/$/, "")} open={linkAudience(link) === "anyone"} />
}

type Target = { id: string }

export const createKey = (onClick?: () => void, disabled?: boolean) => (
  <Button size="lg" onClick={onClick} disabled={disabled}>
    <PlusIcon data-icon="inline-start" />
    Create key
  </Button>
)

function Keys({ id, address, open }: Target & { address: string; open: boolean }) {
  const query = useApiQuery(accessKeysQuery(id))
  const [creating, setCreating] = useState(false)
  const [deleting, setDeleting] = useState<AccessKey | null>(null)
  // This section and its rows, for the page before it knows its tunnel; 0 when there is none.
  const keys = useCount("keys", query.data && (open && !query.data.items.length ? 0 : 1 + query.data.items.length), 1)
  // The team doesn't let this person in, so a key of theirs would open nothing.
  if (query.error instanceof ApiError && query.error.status === 404) return null
  if (open && keys < 2) return null
  const loading = Array.from({ length: keys - 1 }, (_, index) => (
    <div key={index} className="flex min-h-12 items-center border-b border-divider">
      <TextSkeleton className="w-48" />
    </div>
  ))
  return (
    <Section title="Access keys" action={!open && createKey(() => setCreating(true), !query.data)}>
      <p className="border-b border-divider py-3 text-sm text-muted-foreground">
        {open ? "Not needed while anyone can open it." : "For scripts and webhooks that can’t sign in."}
      </p>
      {query.data ? (
        query.data.items.map((key) => (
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
            <Button variant="ghost" size="icon-lg" aria-label={`Delete ${key.name}`} onClick={() => setDeleting(key)}>
              <TrashIcon />
            </Button>
          </div>
        ))
      ) : query.isError ? (
        <LoadError what="the access keys" error={query.error} retry={() => query.refetch()} instead={loading} />
      ) : (
        loading
      )}
      {creating && <CreateKey id={id} address={address} onClose={() => setCreating(false)} />}
      <DeleteKey id={id} accessKey={deleting} onClose={() => setDeleting(null)} />
    </Section>
  )
}

function CreateKey({ id, address, onClose }: Target & { address: string; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState("")
  const create = useMutation({
    mutationFn: () => createAccessKey(id, name.trim()),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: accessKeysQuery(id).queryKey }),
  })
  const secret = create.data?.secret
  return (
    // While the key is shown, only Done closes it: a stray click outside would lose the key.
    <Dialog open onOpenChange={(next) => !next && !create.isPending && !secret && onClose()}>
      <DialogContent className="gap-4 sm:max-w-lg" showCloseButton={!secret}>
        <DialogHeader>
          <DialogTitle>{secret ? create.data?.name : "Create access key"}</DialogTitle>
        </DialogHeader>
        {secret ? (
          <OneTimeSecret secrets={[{ value: secret, copyLabel: "Copy key" }]} onDone={onClose}>
            <div className="flex min-w-0 flex-col gap-1.5">
              <span className="text-sm text-muted-foreground">In a script</span>
              <CommandBlock command={`curl -H "Paperboat-Access-Token: ${secret}" ${address}`} />
            </div>
            <div className="flex min-w-0 flex-col gap-1.5">
              <span className="text-sm text-muted-foreground">As a webhook link</span>
              <CommandBlock command={`${address}/?paperboat-access-token=${secret}`} label="Copy link" />
            </div>
          </OneTimeSecret>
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
              <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={create.isPending}>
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

function DeleteKey({ id, accessKey, onClose }: Target & { accessKey: AccessKey | null; onClose: () => void }) {
  const queryClient = useQueryClient()
  const remove = useMutation({
    mutationFn: (key: string) => deleteAccessKey(id, key),
    onSettled: () => queryClient.invalidateQueries({ queryKey: accessKeysQuery(id).queryKey }),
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
            disabled={remove.isPending}
            onClick={() => {
              if (accessKey) remove.mutate(accessKey.id)
              onClose()
            }}
          >
            {remove.isPending ? "Deleting…" : "Delete"}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
