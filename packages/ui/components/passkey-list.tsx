"use client"

import { PencilSimpleIcon, PlusIcon, TrashIcon } from "@phosphor-icons/react"
import { useQueryClient, type QueryKey, type UseQueryResult } from "@tanstack/react-query"
import { useState } from "react"
import { Button } from "@/components/button"
import { CodeField } from "@/components/code-field"
import { TextField } from "@/components/fields"
import { FormDialog } from "@/components/form-dialog"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { ActionMenu, type DialogControl } from "@/components/row-menu"
import { Section, SettingRow } from "@/components/section"
import { TextSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"
import { Skeleton } from "@/components/ui/skeleton"
import { useCount } from "@/lib/last-count"
import {
  createPasskey,
  signalAccepted,
  usePasskeysWork,
  type CreationOptions,
  type PasskeyAnswer,
  type PasskeyList,
} from "@/lib/passkeys"

// Lists of passkeys: those that sign in (console and admin panel) and those that open the vault.

type Named = Pick<PasskeyList["passkeys"][number], "id" | "name" | "created_at" | "last_used_at">

/** One passkey: its name, when it was added and used, and its menu. Without `rename` it can only be removed. */
export function PasskeyRow({
  passkey,
  rename,
  remove,
  removeSays,
}: {
  passkey: Named
  rename?: (name: string) => Promise<unknown>
  remove: () => Promise<unknown>
  /** What is no longer possible without it. */
  removeSays: string
}) {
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
          ...(rename
            ? [
                {
                  key: "rename",
                  label: "Rename",
                  icon: PencilSimpleIcon,
                  dialog: ({ onOpenChange }: DialogControl) => (
                    <RenameDialog name={passkey.name} rename={rename} close={() => onOpenChange(false)} />
                  ),
                },
              ]
            : []),
          {
            key: "remove",
            label: "Remove",
            icon: TrashIcon,
            destructive: true,
            dialog: (control: DialogControl) => (
              <ConfirmAction
                {...control}
                title={`Remove ${passkey.name}?`}
                description={removeSays}
                action="Remove"
                pending="Removing…"
                mutation={{ mutationFn: remove }}
              />
            ),
          },
        ]}
      />
    </SettingRow>
  )
}

function RenameDialog({
  name: present,
  rename,
  close,
}: {
  name: string
  rename: (name: string) => Promise<unknown>
  close: () => void
}) {
  const [name, setName] = useState(present)
  return (
    <FormDialog
      title={`Rename ${present}`}
      action="Save"
      pending="Saving…"
      close={close}
      valid={name.trim() !== ""}
      run={async () => {
        if (name.trim() !== present) await rename(name.trim())
      }}
    >
      {() => (
        <TextField
          id="passkey-name"
          label="Name"
          autoFocus
          autoComplete="off"
          maxLength={64}
          value={name}
          onFocus={(event) => event.target.select()}
          onChange={setName}
        />
      )}
    </FormDialog>
  )
}

/** The "Add passkey" button of a section's heading. */
export function AddPasskeyButton({ disabled, onClick }: { disabled: boolean; onClick: () => void }) {
  return (
    <Button size="lg" variant="outline" disabled={disabled} onClick={onClick}>
      <PlusIcon data-icon="inline-start" />
      Add passkey
    </Button>
  )
}

/** The rest of a section's list: none, or no room for another. */
export function PasskeyCount({ count, maximum }: { count: number; maximum: number }) {
  const says =
    count === 0
      ? "No passkeys"
      : count >= maximum
        ? `You can have ${maximum} passkeys. Remove one to add another.`
        : undefined
  return says && <p className="py-3 text-sm text-muted-foreground">{says}</p>
}

/** How the app asks its server about the passkeys that sign the person in; every change answers with all of them. */
export type PasskeyServer = {
  start: (proof: { password?: string; code?: string }) => Promise<CreationOptions>
  add: (credential: PasskeyAnswer) => Promise<PasskeyList>
  rename: (id: string, name: string) => Promise<PasskeyList>
  remove: (id: string) => Promise<PasskeyList>
}
/** What adding one asks for first, as a new password does. */
export type PasskeyProof = { password: boolean; code: boolean }

/** The passkeys that sign the person in. `on`: whether one may be added; without that and without any, nothing. */
export function SignInPasskeys({
  query,
  queryKey,
  server,
  proof,
  on,
  removeSays = () => "You can no longer sign in with it.",
}: {
  query: UseQueryResult<PasskeyList, Error>
  queryKey: QueryKey
  server: PasskeyServer
  /** Undefined while the page is still loading. */
  proof?: PasskeyProof
  on?: boolean
  removeSays?: (id: string) => string
}) {
  const [adding, setAdding] = useState(false)
  const works = usePasskeysWork()
  const change = usePasskeyListChange(queryKey)
  const { data, isError, error, refetch } = query
  const rows = useCount("sign-in-passkeys", data?.passkeys.length)
  const can = on !== false && works
  if (!can && !(data ? data.passkeys.length : rows)) return null
  const full = data && data.passkeys.length >= data.maximum
  return (
    <Section
      title="Passkeys"
      action={can && <AddPasskeyButton disabled={!data || !proof || full === true} onClick={() => setAdding(true)} />}
    >
      {isError && !data ? (
        <LoadError what="your passkeys" error={error} retry={() => refetch()} />
      ) : !data ? (
        <PasskeysLoading rows={rows} />
      ) : (
        <>
          {data.passkeys.map((passkey) => (
            <PasskeyRow
              key={passkey.id}
              passkey={passkey}
              rename={(name) => server.rename(passkey.id, name).then(change)}
              remove={() => server.remove(passkey.id).then(change)}
              removeSays={removeSays(passkey.id)}
            />
          ))}
          <PasskeyCount count={data.passkeys.length} maximum={data.maximum} />
        </>
      )}
      {adding && proof && (
        <AddSignInPasskey server={server} proof={proof} added={change} close={() => setAdding(false)} />
      )}
    </Section>
  )
}

function PasskeysLoading({ rows }: { rows: number }) {
  if (rows === 0) return <TextSkeleton line="py-3 text-sm" className="w-20" />
  return Array.from({ length: rows }, (_, index) => (
    <SettingRow
      key={index}
      label={<TextSkeleton className="w-24" />}
      description={<TextSkeleton line="" className="w-32" />}
    >
      <Skeleton className="size-8" />
    </SettingRow>
  ))
}

/** Takes a change's answer: the page's list, and what the password manager offers. */
export function usePasskeyListChange(queryKey: QueryKey) {
  const client = useQueryClient()
  return async (list: PasskeyList) => {
    await client.cancelQueries({ queryKey }) // one asked before the change
    client.setQueryData(queryKey, (before: PasskeyList | undefined) => ({ ...before, ...list }))
    signalAccepted(
      list.user_handle,
      list.passkeys.map(({ id }) => id),
    )
  }
}

/** The proof, then the browser's prompt. A closed prompt leaves the dialog, which asks for no second proof. */
export function AddSignInPasskey({
  server,
  proof,
  added,
  close,
}: {
  server: PasskeyServer
  proof: PasskeyProof
  added: (list: PasskeyList) => Promise<unknown>
  close: () => void
}) {
  const [password, setPassword] = useState("")
  const [code, setCode] = useState("")
  const [proven, setProven] = useState<CreationOptions>()
  const asks = !proven && (proof.password || proof.code)
  return (
    <FormDialog
      title="Add passkey"
      action="Continue"
      pending="Continuing…"
      close={close}
      valid={!asks || ((!proof.password || password !== "") && (!proof.code || code !== ""))}
      run={async () => {
        const options =
          proven ?? (await server.start({ ...(proof.password && { password }), ...(proof.code && { code }) }))
        setProven(options)
        const made = await createPasskey(options)
        if (!made) return false
        await added(await server.add(made))
      }}
    >
      {(error) =>
        asks ? (
          <>
            {proof.password && (
              <TextField
                label="Password"
                type="password"
                autoComplete="current-password"
                required
                autoFocus
                value={password}
                onChange={setPassword}
              />
            )}
            {proof.code && <CodeField autoFocus={!proof.password} value={code} onChange={setCode} error={error} />}
          </>
        ) : (
          <p className="text-sm text-muted-foreground">Your browser asks for your fingerprint, face or PIN.</p>
        )
      }
    </FormDialog>
  )
}
