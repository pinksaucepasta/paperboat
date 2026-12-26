"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { toast } from "sonner"
import { useApiQuery } from "@/lib/api"
import {
  createRegion,
  deleteRegion,
  refreshNetwork,
  regionIdFor,
  renameRegion,
  validRegionId,
  type Region,
  type scopeOf,
} from "@/lib/network"
import { usableDomains, workspaceDomainsQuery } from "@/lib/workspace-domains"
import { ConfirmAction } from "@/components/list-toolbar"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { ErrorMessage } from "@/components/error-reference"
import { UseSharedNode } from "@/components/network/node-sharing"
import { GivenCode } from "@/components/selfhost/add-dialog"

type Scope = ReturnType<typeof scopeOf>

/**
 * New region: its name and its ID. The ID is suggested from the name until it is typed; it never changes afterwards, because the
 * servers, the addresses of TCP and UDP tunnels and the owner's DNS records carry it, so the dialog shows where it will stand.
 * With a code for somebody else's node, the region starts with that node.
 */
export function NewRegionDialog({
  workspace,
  scope,
  onClose,
}: {
  workspace: string
  scope: Scope
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const [name, setName] = useState("")
  const [typed, setTyped] = useState<string>()
  const id = typed ?? regionIdFor(name)
  const domain = usableDomains(
    useApiQuery({ ...workspaceDomainsQuery(workspace), enabled: Boolean(workspace) }).data,
  )[0]
  const save = useMutation({
    mutationFn: () => createRegion(scope, name.trim(), id),
    onSuccess: async (saved) => {
      await refreshNetwork(queryClient)
      toast.success(`${saved.name} created`)
      onClose()
    },
  })
  const [withCode, setWithCode] = useState(false)
  const wrong = id !== "" && !validRegionId(id)
  const ready = Boolean(name.trim()) && validRegionId(id)
  const fields = (
    <>
      <RegionNameField
        placeholder="Europe"
        value={name}
        onChange={(value) => {
          save.reset()
          setName(value)
        }}
      />
      <Field className="gap-1.5" data-invalid={wrong || undefined}>
        <FieldLabel htmlFor="region-id">ID</FieldLabel>
        <Input
          id="region-id"
          className="font-mono"
          placeholder="eu"
          maxLength={40}
          value={id}
          onChange={(event) => {
            save.reset()
            setTyped(event.target.value.toLowerCase())
          }}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          aria-invalid={wrong || undefined}
          aria-describedby="region-id-help"
        />
        <p id="region-id-help" className="text-xs text-muted-foreground">
          {wrong ? (
            "Lowercase letters, digits and dashes. It starts with a letter."
          ) : (
            <>
              Part of your TCP and UDP tunnel addresses:{" "}
              <span className="font-mono wrap-anywhere text-foreground">
                {id || "eu"}.{domain ?? "your-domain.com"}:12345
              </span>
              . It can’t be changed later.
            </>
          )}
        </p>
      </Field>
    </>
  )
  if (withCode)
    return (
      <UseSharedNode
        scope={scope}
        title="Add region with a shared node"
        region={{ name: name.trim(), node_prefix: id.slice(0, 24).replace(/-+$/, "") || "eu" }}
        ready={ready}
        into={async (accept) => {
          const made = await createRegion(scope, name.trim(), id)
          try {
            return await accept(made.id)
          } catch (error) {
            // Without its node the region is not wanted. If the node did get there, the server refuses this.
            await deleteRegion(scope, made).catch(() => {})
            throw error
          }
        }}
        close={onClose}
      >
        {fields}
      </UseSharedNode>
    )
  return (
    <RegionForm title="Add region" action="Create region" ready={ready} save={save} onClose={onClose}>
      {fields}
      <GivenCode onCode={() => setWithCode(true)} />
    </RegionForm>
  )
}

/** Renames a region. Only the name changes; its ID and every address stay. */
export function RenameRegionDialog({ scope, region, onClose }: { scope: Scope; region: Region; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState(region.name)
  const trimmed = name.trim()
  const save = useMutation({
    mutationFn: () => renameRegion(scope, region, trimmed),
    onSuccess: async (saved) => {
      await refreshNetwork(queryClient)
      toast.success(`Renamed to ${saved.name}`)
      onClose()
    },
  })
  return (
    <RegionForm
      title={`Rename ${region.name}`}
      action="Rename"
      ready={trimmed.length > 0 && trimmed !== region.name}
      save={save}
      onClose={onClose}
    >
      <RegionNameField
        value={name}
        onChange={(value) => {
          save.reset()
          setName(value)
        }}
      />
    </RegionForm>
  )
}

function RegionNameField({
  value,
  onChange,
  placeholder,
}: {
  value: string
  onChange: (value: string) => void
  placeholder?: string
}) {
  return (
    <Field className="gap-1.5">
      <FieldLabel htmlFor="region-name">Name</FieldLabel>
      <Input
        id="region-name"
        autoFocus
        placeholder={placeholder}
        maxLength={48}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        autoComplete="off"
        spellCheck={false}
      />
    </Field>
  )
}

/** The dialog around a region's fields; the server's refusal is shown under them. */
function RegionForm({
  title,
  action,
  ready,
  save,
  onClose,
  children,
}: {
  title: string
  action: string
  ready: boolean
  save: { isPending: boolean; isError: boolean; error: unknown; mutate: () => void }
  onClose: () => void
  children: React.ReactNode
}) {
  return (
    <Dialog open onOpenChange={(open) => !open && !save.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
        </DialogHeader>
        <form
          className="flex min-w-0 flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            if (ready && !save.isPending) save.mutate()
          }}
        >
          {children}
          {save.isError && (
            <p className="text-sm text-destructive">
              <ErrorMessage error={save.error} />
            </p>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" size="lg" onClick={onClose} disabled={save.isPending}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={!ready || save.isPending}>
              {save.isPending ? "Saving…" : action}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/**
 * Removes a region after its name is typed. A region with servers, or one a workspace uses, is refused (409
 * `region_in_use`): the server's sentence says what to do first, and ConfirmAction shows it in place.
 */
export function RemoveRegionAction({
  scope,
  region,
  open,
  onOpenChange,
  onRemoved,
}: {
  scope: Scope
  region: Region
  open: boolean
  onOpenChange: (open: boolean) => void
  onRemoved?: () => void
}) {
  const queryClient = useQueryClient()
  return (
    <ConfirmAction
      open={open}
      onOpenChange={onOpenChange}
      title={`Remove ${region.name}?`}
      description="Only a region with no nodes that no workspace uses can be removed."
      action="Remove region"
      pending="Removing…"
      confirmName={region.name}
      mutation={{
        mutationFn: () => deleteRegion(scope, region),
        onSuccess: async () => {
          await refreshNetwork(queryClient)
          toast.success(`${region.name} removed`)
          onRemoved?.()
        },
      }}
    />
  )
}
