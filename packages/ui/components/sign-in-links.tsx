"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { useParams, useSearchParams } from "next/navigation"
import { useState } from "react"
import { Button } from "@/components/button"
import { Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { NewPassword } from "@/components/new-password"
import { Skeleton } from "@/components/ui/skeleton"
import { useLinkToken } from "@/lib/link-token"

// The sign-in ways of a server with its own accounts that arrive by an address: a one-time link and the way back from a
// provider. The app says how it looks (`Card`), how it asks its server (`send`) and what follows.

type Card = React.ComponentType<{ title: string; children: React.ReactNode }>
/** POSTs to /v1/auth/`path`. */
type Send = <T>(path: string, body: object) => Promise<T>

export type LinkInfo = {
  kind: string
  email?: string
  team_name?: string
  needs_name: boolean
  needs_password: boolean
}

const toSignIn = () => window.location.assign("/login")

/** A one-time link. Opening it only reads what it is for; the button is what uses it. */
export function OneTimeLink<T>({
  Card,
  send,
  onUsed,
  says,
  nameField,
}: {
  Card: Card
  send: Send
  onUsed: (result: T, link: LinkInfo) => void
  /** The heading and the button of a link. */
  says: (link: LinkInfo) => { title: string; action: string; pending: string }
  nameField: { maxLength: number; autoFocus?: boolean }
}) {
  const token = useLinkToken()
  const link = useQuery({
    queryKey: ["one-time-link", token],
    queryFn: () => send<LinkInfo>("links/inspect", { token }),
    enabled: Boolean(token),
    staleTime: Infinity,
    retry: false,
  })
  const [name, setName] = useState("")
  const [password, setPassword] = useState("")
  const use = useMutation({
    mutationFn: () =>
      send<T>("links/use", {
        token,
        ...(link.data?.needs_name && { name: name.trim() }),
        ...(link.data?.needs_password && { password }),
      }),
    onSuccess: (result) => onUsed(result, link.data!),
  })
  if (token === "" || link.isError)
    return (
      <Card title="This link does not work">
        {link.error ? (
          <Failed error={link.error} />
        ) : (
          <p className="text-sm text-muted-foreground">Open it again from where you got it.</p>
        )}
        <Button size="lg" variant="outline" onClick={toSignIn}>
          Go to sign-in
        </Button>
      </Card>
    )
  if (!link.data)
    return (
      <Card title="One-time link">
        <Skeleton className="h-7 w-full" />
        <Skeleton className="h-8 w-full" />
      </Card>
    )
  const { title, action, pending } = says(link.data)
  return (
    <Card title={title}>
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          use.mutate()
        }}
      >
        {link.data.email && <p className="truncate text-sm text-muted-foreground">{link.data.email}</p>}
        {link.data.needs_name && (
          <TextField label="Name" autoComplete="name" required {...nameField} value={name} onChange={setName} />
        )}
        {link.data.needs_password && <NewPassword value={password} onChange={setPassword} />}
        <Failed error={use.error} />
        <Button type="submit" size="lg" disabled={use.isPending}>
          {use.isPending ? pending : action}
        </Button>
      </form>
    </Card>
  )
}

/** Back from a sign-in provider, or from the company of `team`: its answer goes to the server once, then `onDone` gets what the server said. */
export function useProviderReturn<T>(send: Send, onDone: (result: T) => void, team?: string) {
  const { providerId } = useParams<{ providerId: string }>()
  const path = team ? `teams/${encodeURIComponent(team)}` : `providers/${encodeURIComponent(providerId)}`
  const params = useSearchParams()
  const code = params.get("code")
  const state = params.get("state")
  // A query, so that the code is handed over once however often this draws.
  const finish = useQuery({
    queryKey: ["provider-return", path, state],
    queryFn: async () => {
      const result = await send<T>(`${path}/callback`, { code, state })
      onDone(result)
      return result ?? null
    },
    enabled: Boolean(code && state),
    staleTime: Infinity,
    gcTime: Infinity,
    retry: false,
  })
  return { result: finish.data, error: finish.error, failed: !code || !state || finish.isError }
}

/** What the way back from a provider shows: that it is under way, or why it failed. */
export function ProviderReturnCard({
  Card,
  failed,
  failedTitle,
  error,
  retry = "/login",
}: {
  Card: Card
  failed: boolean
  failedTitle: string
  error: Error | null
  /** Where to start again. */
  retry?: string
}) {
  if (!failed)
    return (
      <Card title="Signing you in">
        <Skeleton className="h-8 w-full" />
      </Card>
    )
  return (
    <Card title={failedTitle}>
      {error ? (
        <Failed error={error} />
      ) : (
        <p className="text-sm text-muted-foreground">The provider refused the sign-in.</p>
      )}
      <Button variant="outline" size="lg" onClick={() => window.location.assign(retry)}>
        Retry
      </Button>
    </Card>
  )
}
