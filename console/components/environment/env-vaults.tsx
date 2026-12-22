"use client"

import { FileArrowUpIcon, LockSimpleIcon, PlusIcon, VaultIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { useState } from "react"
import { useApiQuery, useWorkspace, type Workspace } from "@/lib/api"
import { lockVault } from "@/lib/envvault/crypto"
import type { VaultPlace } from "@/lib/envvault/places"
import { createNamedVault, deleteNamedVault, listNamedVaults, namedVaultNames, namedVaultsKey } from "@/lib/recipe-vaults"
import { nameHint, validName } from "@/lib/recipes"
import { EnvDialogs, type EnvDialog } from "@/components/environment/env-dialogs"
import { EnvGate } from "@/components/environment/env-gate"
import { EnvTable, type Row } from "@/components/environment/env-table"
import { ErrorMessage } from "@/components/error-reference"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { Crumb, CrumbLink, PageHeader } from "@/components/page-header"
import { DangerZone, SectionHeading } from "@/components/section"
import { EmptySkeleton, TableRowsSkeleton } from "@/components/skeletons"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { useLastCount } from "@/lib/last-count"
import { useShellState } from "@/lib/use-shell-state"

const useNamedVaults = (workspace: Workspace | undefined) =>
  useApiQuery({
    queryKey: namedVaultsKey(workspace?.id ?? ""),
    queryFn: ({ signal }) => listNamedVaults(workspace!.id, signal),
    enabled: Boolean(workspace),
  })

const vaultHref = (name: string) => `/environment/vaults/${encodeURIComponent(name)}`

/** Separate sets of variables, each with the recipes that read it. Their names need no password. */
export function VaultList() {
  const router = useRouter()
  const workspace = useWorkspace()
  const vaults = useNamedVaults(workspace)
  const lastRows = useLastCount(`environment/vaults:${workspace?.id ?? ""}`, vaults.data?.length)
  const [creating, setCreating] = useShellState("environment/env-vaults.tsx:creating", false)
  const create = (
    <Button size="lg" onClick={() => setCreating(true)}>
      <PlusIcon data-icon="inline-start" />
      New vault
    </Button>
  )
  return (
    <section className="flex flex-col gap-3">
      {vaults.isError && !vaults.data ? (
        <LoadError what="vaults" error={vaults.error} retry={() => vaults.refetch()} />
      ) : !vaults.data && lastRows === 0 ? (
        <EmptySkeleton />
      ) : vaults.data?.length === 0 ? (
        <Empty className="py-16">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <VaultIcon />
            </EmptyMedia>
            <EmptyTitle>No vaults yet</EmptyTitle>
            <EmptyDescription>A vault holds variables that only machines set up by a recipe get.</EmptyDescription>
          </EmptyHeader>
          {create}
        </Empty>
      ) : (
        <>
          <SectionHeading
            title="Vaults"
            info={{ title: "Variables for recipes", body: "Only machines set up by a recipe that names the vault get them." }}
            action={create}
          />
          <table className="w-full table-fixed text-sm">
            <thead className="border-b border-divider text-left text-xs text-muted-foreground">
              <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
                <th>Name</th>
                <th>Read by</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-divider border-b border-divider">
              {!vaults.data ? (
                <TableRowsSkeleton rows={lastRows ?? 3} columns={[{ bar: "w-32" }, { bar: "w-28" }]} />
              ) : (
                vaults.data.map((vault) => (
                  <tr key={vault.name} className="relative transition-colors hover:bg-surface [&>td]:h-14 [&>td]:px-3">
                    <td>
                      <Link
                        href={vaultHref(vault.name)}
                        className="block truncate font-medium outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
                      >
                        {vault.name}
                      </Link>
                    </td>
                    <td className="truncate text-muted-foreground">{vault.recipes.join(", ") || "No recipe"}</td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </>
      )}
      {creating && workspace && (
        <CreateDialog
          workspace={workspace}
          onClose={() => setCreating(false)}
          onCreated={(name) => {
            setCreating(false)
            router.push(vaultHref(name))
          }}
        />
      )}
    </section>
  )
}

function CreateDialog({
  workspace,
  onClose,
  onCreated,
}: {
  workspace: Workspace
  onClose: () => void
  onCreated: (name: string) => void
}) {
  const client = useQueryClient()
  const [name, setName] = useShellState("environment/env-vaults.tsx:name", "")
  const create = useMutation({
    mutationFn: () => createNamedVault(workspace.id, name, workspace.kind === "team" ? workspace.id : undefined),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: namedVaultsKey(workspace.id) })
      onCreated(name)
    },
  })
  const valid = validName(name)
  return (
    <Dialog open onOpenChange={(open) => !open && !create.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>New vault</DialogTitle>
        </DialogHeader>
        {/* Its key is made in this browser, so the variables are unlocked first. */}
        <EnvGate title="Unlock your variables to create a vault.">
          <form
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (valid && !create.isPending) create.mutate()
            }}
          >
            <Field className="gap-1.5">
              <FieldLabel htmlFor="vault-name">Name</FieldLabel>
              <Input
                id="vault-name"
                value={name}
                onChange={(event) => setName(event.target.value)}
                autoComplete="off"
                spellCheck={false}
                autoFocus
              />
              {create.isError ? (
                <FieldError>
                  <ErrorMessage error={create.error} />
                </FieldError>
              ) : (
                <p className="text-xs text-muted-foreground">{nameHint}</p>
              )}
            </Field>
            <DialogFooter>
              <Button type="button" variant="ghost" size="lg" onClick={onClose} disabled={create.isPending}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={!valid || create.isPending}>
                {create.isPending ? "Creating…" : "Create"}
              </Button>
            </DialogFooter>
          </form>
        </EnvGate>
      </DialogContent>
    </Dialog>
  )
}

/** One vault: the recipes that read it, its variables, and its deletion (refused while a recipe reads it). */
export function VaultPage({ name }: { name?: string }) {
  const router = useRouter()
  const client = useQueryClient()
  const workspace = useWorkspace()
  const vaults = useNamedVaults(workspace)
  const [confirming, setConfirming] = useState(false)
  const vault = vaults.data?.find((entry) => entry.name === name)
  return (
    <>
      <PageHeader>
        <CrumbLink href="/environment/vaults">Environment</CrumbLink>
        {name ? <Crumb>{name}</Crumb> : <Skeleton className="my-0.5 h-4 w-24" />}
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
        {vaults.isError && !vaults.data ? (
          <LoadError what="this vault" error={vaults.error} retry={() => vaults.refetch()} />
        ) : vaults.data && !vault ? (
          <p className="py-12 text-center text-sm text-muted-foreground">This vault doesn’t exist.</p>
        ) : (
          <>
            <div className="flex min-w-0 flex-col gap-1">
              <h1 className="min-w-0 font-heading text-2xl font-semibold tracking-tight wrap-anywhere">
                {name ?? <Skeleton className="my-1 h-6 w-40" />}
              </h1>
              <div className="text-sm text-muted-foreground">
                {!vault ? (
                  <Skeleton className="my-0.5 h-4 w-40" />
                ) : vault.recipes.length ? (
                  `Read by ${vault.recipes.length === 1 ? "recipe" : "recipes"} ${vault.recipes.join(", ")}`
                ) : (
                  "No recipe reads this vault"
                )}
              </div>
            </div>
            <EnvGate>
              {workspace && name && <VaultVariables key={`${workspace.id} ${name}`} place={{ vault: name, workspace: workspace.id }} />}
            </EnvGate>
            {vault && (
              <DangerZone
                title="Delete vault"
                description="Its variables are deleted for good."
                action="Delete"
                onAction={() => setConfirming(true)}
              >
                <ConfirmAction
                  open={confirming}
                  onOpenChange={setConfirming}
                  title={`Delete ${vault.name}?`}
                  description="Its variables are deleted for good."
                  confirmName={vault.name}
                  action="Delete"
                  pending="Deleting…"
                  mutation={{
                    mutationFn: () => deleteNamedVault(workspace!.id, vault.name),
                    onSuccess: () => {
                      router.push("/environment/vaults")
                      return client.invalidateQueries({ queryKey: namedVaultsKey(workspace!.id) })
                    },
                  }}
                />
              </DangerZone>
            )}
          </>
        )}
      </main>
    </>
  )
}

function VaultVariables({ place }: { place: VaultPlace }) {
  const [dialog, setDialog] = useShellState<EnvDialog | null>("environment/env-vaults.tsx:dialog", null)
  const names = useApiQuery({
    queryKey: ["env-names", place.workspace, "vault", place.vault],
    queryFn: () => namedVaultNames(place.workspace, place.vault),
  })
  const lastRows = useLastCount(`environment/vault:${place.workspace}:${place.vault}`, names.data?.length)
  const rows: Row[] | undefined = names.data?.map((name) => ({ name, place }))
  const label = () => `Vault ${place.vault}`
  if (names.isError && !names.data) {
    return <LoadError what="its variables" error={names.error} retry={() => names.refetch()} />
  }
  return (
    <section className="flex flex-col gap-3" data-variables>
      <SectionHeading
        title="Variables"
        action={
          <span className="flex flex-wrap items-center justify-end gap-2">
            <Button variant="ghost" size="lg" className="text-muted-foreground" onClick={lockVault}>
              <LockSimpleIcon data-icon="inline-start" />
              Lock
            </Button>
            <Button variant="outline" size="lg" onClick={() => setDialog({ kind: "import" })}>
              <FileArrowUpIcon data-icon="inline-start" />
              Import .env
            </Button>
            <Button size="lg" onClick={() => setDialog({ kind: "add" })}>
              <PlusIcon data-icon="inline-start" />
              Add variable
            </Button>
          </span>
        }
      />
      <EnvTable
        rows={rows}
        label={label}
        places={false}
        empty="No variables yet."
        skeletonRows={lastRows}
        onOpen={setDialog}
      />
      <EnvDialogs
        dialog={dialog}
        items={rows ?? []}
        place={place}
        label={label}
        onOpen={setDialog}
        onClose={() => setDialog(null)}
      />
    </section>
  )
}
