"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useRef, useState } from "react"
import { passkeyServer, signInMethodsQuery, signInOptionsQuery, signInPasskeysQuery } from "@/lib/accounts"
import { useApiQuery } from "@/lib/api"
import {
  checkPassword,
  makePasskey,
  maximumPasskeys,
  passkeysQuery,
  removePasskey,
  renamePasskey,
  savePasskey,
  sharePasskey,
  usePasskeyChange,
  usePasskeySupport,
  useVaultPasskeys,
  type NewPasskey,
} from "@/lib/envvault/passkeys"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogTitle } from "@/components/dialog"
import { ErrorMessage } from "@/components/error-reference"
import { Input } from "@/components/input"
import { LoadError } from "@/components/load-error"
import {
  AddPasskeyButton,
  AddSignInPasskey,
  PasskeyCount,
  PasskeyRow,
  usePasskeyListChange,
} from "@/components/passkey-list"
import { Section } from "@/components/section"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { useFeature } from "@/lib/features"

/** The passkeys that unlock the vault, under its password. While it is locked they can only be removed. */
export function EnvPasskeys({ locked = false }: { locked?: boolean }) {
  const [adding, setAdding] = useState(false)
  const support = usePasskeySupport()
  const { data, known, isError, error, refetch } = useVaultPasskeys()
  const passkeys = data?.passkeys
  const { loading } = useSignInPasskeys() // before it is asked for
  const full = passkeys?.length === maximumPasskeys
  const rename = usePasskeyChange(({ id, name }: { id: string; name: string }) => renamePasskey(id, name))
  const remove = usePasskeyChange(removePasskey)
  if (locked ? !known && !isError : support === "no" && !passkeys?.length) return null
  return (
    <Section
      title="Passkeys"
      action={
        !locked &&
        support !== "no" && <AddPasskeyButton disabled={!passkeys || full || loading} onClick={() => setAdding(true)} />
      }
    >
      {isError && !passkeys && <LoadError what="your passkeys" error={error} retry={() => refetch()} />}
      {passkeys?.map((passkey) => (
        <PasskeyRow
          key={passkey.id}
          passkey={passkey}
          rename={locked ? undefined : (name) => rename.mutateAsync({ id: passkey.id, name })}
          remove={() => remove.mutateAsync(passkey.id)}
          removeSays="It no longer unlocks your vault. Your password still does."
        />
      ))}
      {passkeys && !(locked && full) && <PasskeyCount count={passkeys.length} maximum={maximumPasskeys} />}
      {adding && <AddPasskeyDialog onClose={() => setAdding(false)} />}
    </Section>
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

/**
 * On a server with its own accounts: the sign-in passkeys that do not open the vault yet, and how to add one. Undefined
 * where the vault has passkeys of its own; `loading` until that is known.
 */
export function useSignInPasskeys() {
  const own = useFeature("own_accounts")
  const options = useApiQuery({ ...signInOptionsQuery, enabled: own })
  const on = own && options.data?.passkeys !== false
  const list = useApiQuery({ ...signInPasskeysQuery, enabled: on })
  const methods = useApiQuery({ ...signInMethodsQuery, enabled: on })
  const vault = useVaultPasskeys()
  if (!on) return { loading: false }
  if (!options.data || !list.data || !methods.data || !vault.data) return { loading: true }
  const has = new Set(vault.data.passkeys.map(({ id }) => id))
  return {
    loading: false,
    usable: list.data.passkeys.filter(({ id }) => !has.has(id)),
    proof: { password: methods.data.password, code: methods.data.second_factor.on },
  }
}

/** The passkey for the sign-in, which the vault then uses too. */
export function SignInPasskeyFirst({
  proof,
  onAdded,
  onClose,
}: {
  proof: { password: boolean; code: boolean }
  onAdded?: () => void
  onClose: () => void
}) {
  const change = usePasskeyListChange(signInPasskeysQuery.queryKey)
  const done = useRef(false)
  return (
    <AddSignInPasskey
      server={passkeyServer}
      proof={proof}
      added={(list) => {
        done.current = true
        return change(list)
      }}
      close={() => (done.current ? onAdded?.() : onClose())}
    />
  )
}

/** The password (also while the vault is open: whoever sits at an open screen adds nothing), the browser's prompt, a name. */
export function AddPasskeyDialog({ onClose }: { onClose: () => void }) {
  const [password, setPassword] = useState("")
  const client = useQueryClient()
  const { loading, usable, proof } = useSignInPasskeys()
  const make = useMutation({
    mutationFn: async () => {
      await checkPassword(password)
      if (!usable) return makePasskey(password)
      const passkeys = await sharePasskey(password, usable)
      if (!passkeys) return undefined
      onClose()
      client.setQueryData(passkeysQuery.queryKey, passkeys)
    },
    // A closed prompt leaves the form as it was.
    onSuccess: (passkey) => passkey && setPassword(""),
  })
  if (usable?.length === 0 && proof && !make.isPending) return <SignInPasskeyFirst proof={proof} onClose={onClose} />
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
