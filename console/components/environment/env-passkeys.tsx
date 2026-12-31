"use client"

import { PencilSimpleIcon, PlusIcon, TrashIcon } from "@phosphor-icons/react"
import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import {
  checkPassword,
  makePasskey,
  maximumPasskeys,
  removePasskey,
  renamePasskey,
  savePasskey,
  usePasskeyChange,
  usePasskeySupport,
  useVaultPasskeys,
  type NewPasskey,
  type VaultPasskey,
} from "@/lib/envvault/passkeys"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogTitle } from "@/components/dialog"
import { ErrorMessage } from "@/components/error-reference"
import { Input } from "@/components/input"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { ActionMenu, type DialogControl } from "@/components/row-menu"
import { Section, SettingRow } from "@/components/section"
import { Time } from "@/components/time"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"

/** The passkeys that unlock the vault, under its password. While it is locked they can only be removed. */
export function EnvPasskeys({ locked = false }: { locked?: boolean }) {
  const [adding, setAdding] = useState(false)
  const support = usePasskeySupport()
  const { data, known, isError, error, refetch } = useVaultPasskeys()
  const passkeys = data?.passkeys
  if (locked ? !known && !isError : support === "no" && !passkeys?.length) return null
  const full = passkeys?.length === maximumPasskeys
  return (
    <Section
      title="Passkeys"
      action={
        !locked &&
        support !== "no" && (
          <Button size="lg" variant="outline" disabled={!passkeys || full} onClick={() => setAdding(true)}>
            <PlusIcon data-icon="inline-start" />
            Add passkey
          </Button>
        )
      }
    >
      {isError && !passkeys && <LoadError what="your passkeys" error={error} retry={() => refetch()} />}
      {passkeys?.length === 0 && <p className="py-3 text-sm text-muted-foreground">No passkeys</p>}
      {passkeys?.map((passkey) => (
        <PasskeyRow key={passkey.id} passkey={passkey} locked={locked} />
      ))}
      {full && !locked && (
        <p className="py-3 text-sm text-muted-foreground">
          You can have {maximumPasskeys} passkeys. Remove one to add another.
        </p>
      )}
      {adding && <AddPasskeyDialog onClose={() => setAdding(false)} />}
    </Section>
  )
}

function PasskeyRow({ passkey, locked }: { passkey: VaultPasskey; locked: boolean }) {
  const remove = usePasskeyChange(removePasskey)
  return (
    <SettingRow
      label={passkey.name}
      description={
        <>
          <span className="max-md:hidden">
            Added <Time iso={passkey.created_at} day /> ·{" "}
          </span>
          {passkey.last_used_at ? (
            <>
              Last used <Time iso={passkey.last_used_at} relative />
            </>
          ) : (
            "Never used"
          )}
        </>
      }
    >
      <ActionMenu
        label={`Actions for ${passkey.name}`}
        actions={[
          ...(locked
            ? []
            : [
                {
                  key: "rename",
                  label: "Rename",
                  icon: PencilSimpleIcon,
                  dialog: ({ onOpenChange }: DialogControl) => (
                    <RenameDialog passkey={passkey} onClose={() => onOpenChange(false)} />
                  ),
                },
              ]),
          {
            key: "remove",
            label: "Remove",
            icon: TrashIcon,
            destructive: true,
            dialog: (control) => (
              <ConfirmAction
                {...control}
                title={`Remove ${passkey.name}?`}
                description="It no longer unlocks your vault. Your password still does."
                action="Remove"
                pending="Removing…"
                mutation={{ mutationFn: () => remove.mutateAsync(passkey.id) }}
              />
            ),
          },
        ]}
      />
    </SettingRow>
  )
}

function RenameDialog({ passkey, onClose }: { passkey: VaultPasskey; onClose: () => void }) {
  const rename = usePasskeyChange((name: string) => renamePasskey(passkey.id, name), onClose)
  return (
    <Dialog open onOpenChange={(open) => !open && !rename.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>Rename {passkey.name}</DialogTitle>
        <NameForm
          name={passkey.name}
          pending={rename.isPending}
          error={rename.error}
          onSubmit={(name) => (name === passkey.name ? onClose() : rename.mutate(name))}
          onCancel={onClose}
        />
      </DialogContent>
    </Dialog>
  )
}

function NameForm({
  name: initial,
  pending,
  error,
  onSubmit,
  onCancel,
}: {
  name: string
  pending: boolean
  error: Error | null
  onSubmit: (name: string) => void
  onCancel: () => void
}) {
  const [name, setName] = useState(initial)
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        if (name.trim()) onSubmit(name.trim())
      }}
    >
      <Field className="gap-1.5">
        <FieldLabel htmlFor="passkey-name">Name</FieldLabel>
        <Input
          id="passkey-name"
          autoFocus
          autoComplete="off"
          maxLength={64}
          value={name}
          onFocus={(event) => event.target.select()}
          onChange={(event) => setName(event.target.value)}
        />
        {error && (
          <FieldError>
            <ErrorMessage error={error} />
          </FieldError>
        )}
      </Field>
      <DialogFooter>
        <Button type="button" variant="outline" size="lg" disabled={pending} onClick={onCancel}>
          Cancel
        </Button>
        <Button type="submit" size="lg" disabled={pending || !name.trim()}>
          {pending ? "Saving…" : "Save"}
        </Button>
      </DialogFooter>
    </form>
  )
}

/** The name of a passkey that was just made, and saving it. */
export function NamePasskey({
  passkey,
  onDone,
  onCancel,
}: {
  passkey: NewPasskey
  onDone: () => void
  onCancel: () => void
}) {
  const save = usePasskeyChange((name: string) => savePasskey({ ...passkey, name }), onDone)
  return (
    <NameForm
      name={passkey.name}
      pending={save.isPending}
      error={save.error}
      onSubmit={(name) => save.mutate(name)}
      onCancel={onCancel}
    />
  )
}

/** The password (also while the vault is open: whoever sits at an open screen adds nothing), the browser's prompt, a name. */
export function AddPasskeyDialog({ onClose }: { onClose: () => void }) {
  const [password, setPassword] = useState("")
  const make = useMutation({
    mutationFn: async () => {
      await checkPassword(password)
      return makePasskey(password)
    },
    // A closed prompt leaves the form as it was.
    onSuccess: (passkey) => passkey && setPassword(""),
  })
  return (
    <Dialog open onOpenChange={(open) => !open && !make.isPending && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>{make.data ? "Name your passkey" : "Add passkey"}</DialogTitle>
        {make.data ? (
          <NamePasskey passkey={make.data} onDone={onClose} onCancel={onClose} />
        ) : (
          <form
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              if (password) make.mutate()
            }}
          >
            <Field className="gap-1.5">
              <FieldLabel htmlFor="passkey-password">Environment password</FieldLabel>
              <Input
                id="passkey-password"
                type="password"
                autoFocus
                autoComplete="off"
                value={password}
                onChange={(event) => setPassword(event.target.value)}
              />
              {make.error && (
                <FieldError>
                  <ErrorMessage error={make.error} />
                </FieldError>
              )}
            </Field>
            <DialogFooter>
              <Button type="button" variant="outline" size="lg" disabled={make.isPending} onClick={onClose}>
                Cancel
              </Button>
              <Button type="submit" size="lg" disabled={!password || make.isPending}>
                {make.isPending ? "Continuing…" : "Continue"}
              </Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}
