"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { useParams, useSearchParams } from "next/navigation"
import { useEffect, useState, useSyncExternalStore } from "react"
import { ErrorMessage } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { Logo } from "@/components/logo"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { api, post, type Data } from "@/lib/api"
import type { paths } from "@/lib/api-schema"

// The sign-in ways of a server with its own accounts. Whatever opens the session here ends at /login, which asks for the
// second factor it still needs.

type LinkInfo = paths["/v1/auth/links/inspect"]["post"]["responses"][200]["content"]["application/json"]["data"]

const toSignIn = () => window.location.assign("/login")

const Failed = ({ error }: { error: Error | null }) =>
  error && (
    <p role="alert" className="text-sm text-destructive">
      <ErrorMessage error={error} />
    </p>
  )

function Frame({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="flex w-full max-w-sm flex-col gap-4">
      <div className="flex items-center gap-3">
        <Logo className="h-[18px]" />
        <span className="font-heading text-[18px] leading-none font-semibold tracking-[-0.025em]">paperboat</span>
      </div>
      <h1 className="font-heading text-2xl font-semibold tracking-tight">{title}</h1>
      {children}
    </div>
  )
}

/** "Continue with …" under the sign-in form, for each provider an admin connected. A server without any shows nothing. */
export function ProviderButtons() {
  const options = useQuery({ queryKey: ["sign-in-options"], queryFn: () => api<Data<"/v1/auth/options">>("/v1/auth/options"), retry: false })
  const start = useMutation({
    mutationFn: async (id: string) => {
      const { url } = await post<{ url: string }>(`/v1/auth/providers/${encodeURIComponent(id)}/start`, { purpose: "admin_panel" })
      const target = new URL(url)
      if (target.protocol !== "https:" && target.protocol !== "http:") throw new Error("The provider's address is not a web address.")
      window.location.assign(target.toString())
    },
  })
  if (!options.data?.providers.length) return null
  return (
    <div className="flex flex-col gap-2 border-t border-divider pt-4">
      {options.data.providers.map((provider) => (
        <Button key={provider.provider_id} type="button" variant="outline" size="lg" disabled={start.isPending} onClick={() => start.mutate(provider.provider_id)}>
          Continue with {provider.name}
        </Button>
      ))}
      <Failed error={start.error} />
    </div>
  )
}

/** Back from the provider: its answer goes to the server once. */
export function ProviderReturn() {
  const { providerId } = useParams<{ providerId: string }>()
  const params = useSearchParams()
  const code = params.get("code")
  const state = params.get("state")
  // A query, so that the code is handed over once however often this draws.
  const finish = useQuery({
    queryKey: ["provider-return", providerId, state],
    queryFn: async () => {
      await post(`/v1/auth/providers/${encodeURIComponent(providerId)}/callback`, { code, state })
      toSignIn()
      return true
    },
    enabled: Boolean(code && state),
    staleTime: Infinity,
    gcTime: Infinity,
    retry: false,
  })
  if (code && state && !finish.isError)
    return (
      <Frame title="Signing you in">
        <Skeleton className="h-8 w-full" />
      </Frame>
    )
  return (
    <Frame title="Sign-in failed">
      {finish.error ? <Failed error={finish.error} /> : <p className="text-sm text-muted-foreground">The provider refused the sign-in.</p>}
      <Button size="lg" onClick={toSignIn}>
        Try again
      </Button>
    </Frame>
  )
}

let linkToken: string | undefined

/** The token after the link's #, which browsers send to no server; kept for this visit, past its removal from the address. */
function readToken(): string {
  if (window.location.hash.startsWith("#token=")) linkToken = new URLSearchParams(window.location.hash.slice(1)).get("token") ?? ""
  return linkToken ?? ""
}

/** It is a secret, so it leaves the address bar and the history at once. */
function useLinkToken(): string | undefined {
  const token = useSyncExternalStore(() => () => {}, readToken, () => undefined)
  useEffect(() => {
    if (window.location.hash.startsWith("#token=")) window.history.replaceState(null, "", window.location.pathname)
  }, [token])
  return token
}

/** The link that makes the first admin, or signs an admin back in. Opening it only reads it; the button uses it. */
export function OneTimeLink() {
  const token = useLinkToken()
  const link = useQuery({ queryKey: ["one-time-link", token], queryFn: () => post<LinkInfo>("/v1/auth/links/inspect", { token }), enabled: Boolean(token), staleTime: Infinity, retry: false })
  const [name, setName] = useState("")
  const [password, setPassword] = useState("")
  const info = link.data
  const use = useMutation({
    mutationFn: () => post("/v1/auth/links/use", { token, ...(info?.needs_name && { name: name.trim() }), ...(info?.needs_password && { password }) }),
    onSuccess: toSignIn,
  })
  if (token === "" || link.isError)
    return (
      <Frame title="This link does not work">
        {link.error ? <Failed error={link.error} /> : <p className="text-sm text-muted-foreground">Open it again from where you got it.</p>}
        <Button size="lg" variant="outline" onClick={toSignIn}>
          Go to sign-in
        </Button>
      </Frame>
    )
  if (!info)
    return (
      <Frame title="One-time link">
        <Skeleton className="h-8 w-full" />
      </Frame>
    )
  return (
    <Frame title={info.kind === "first_admin" ? "Make the first admin" : "Admin sign-in"}>
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          use.mutate()
        }}
      >
        {info.email && <p className="truncate text-sm text-muted-foreground">{info.email}</p>}
        {info.needs_name && <TextField label="Name" autoComplete="name" required maxLength={80} value={name} onChange={setName} />}
        {info.needs_password && <TextField label="Password" type="password" autoComplete="new-password" required minLength={12} value={password} onChange={setPassword} hint="12 or more characters." />}
        <Failed error={use.error} />
        <Button type="submit" size="lg" disabled={use.isPending}>
          Continue
        </Button>
      </form>
    </Frame>
  )
}
