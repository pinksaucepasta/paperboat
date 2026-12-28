"use client"

import { queryOptions, useMutation } from "@tanstack/react-query"
import { readAnswer, refusal } from "@/lib/request"
import { api, ApiError, checked, send, type Data, type Schemas } from "@/lib/api"
import { queryKeys } from "@/lib/query-keys"

/*
 * Connecting GitHub for config sync. `pb config` (or Config sync here) starts it; this console
 * reviews and approves the request, GitHub returns to the server, and the server sends the browser
 * to /github/callback, which finishes it with this session. The API answers JSON only. Contract: 2026-10-23 (PLAN Log).
 */

/** On: GitHub returns through the server's callback to /github/callback (server 2026.10.23.40, f69bcadb). */
export const githubLive = true

export type GitHubStatus = Schemas["GitHubStatus"]
export type GitHubAccount = Schemas["GitHubAccount"]
/** `connected_account_id`: the account this connect added or renewed. */
export type GitHubConnection = Data<"/v1/github/oauth/callback", "post">

/** A `pb` request to connect GitHub, as the console reviews it (nothing is used up by reading it). */
export type GitHubLinkReview = Data<"/v1/github/native-links/{link_id}/review", "post">

export const githubStatusQuery = queryOptions({
  queryKey: queryKeys.githubStatus,
  queryFn: ({ signal }) => api<GitHubStatus>("github/status", { signal }),
  enabled: githubLive,
  staleTime: 30_000,
})

const json = { "content-type": "application/json" }
const linkPath = (id: string) => `github/native-links/${encodeURIComponent(id)}`

export const reviewLink = (id: string, token: string, signal?: AbortSignal) =>
  api<GitHubLinkReview>(`${linkPath(id)}/review`, {
    method: "POST",
    headers: json,
    body: JSON.stringify({ token }),
    signal,
  })

/**
 * What this tab left for GitHub with: when each connected account was last validated, which tells an account connected
 * now from an earlier one, and the account it is about, if one was named.
 */
const startedKey = "pb-github-connect"
export function startedConnect(): { validated: Record<string, string>; account?: string } | null {
  try {
    return JSON.parse(sessionStorage.getItem(startedKey) ?? "null")
  } catch {
    return null
  }
}
async function leaveWith<T>(start: Promise<T>, account?: string): Promise<T> {
  const [answer, status] = await Promise.all([start, api<GitHubStatus>("github/status").catch(() => null)])
  const validated = status && Object.fromEntries(status.accounts.map((each) => [each.id, each.last_validated_at]))
  try {
    sessionStorage.setItem(startedKey, JSON.stringify(validated && { validated, account }))
  } catch {}
  return answer
}

/** One use: returns GitHub's authorization page for this request. */
export const approveLink = (id: string, token: string) =>
  leaveWith(
    api<Data<"/v1/github/native-links/{link_id}/approve", "post">>(`${linkPath(id)}/approve`, {
      method: "POST",
      headers: json,
      body: JSON.stringify({ token }),
    }),
  )

export const cancelLink = (id: string, token: string) =>
  api<unknown>(`${linkPath(id)}/cancel`, { method: "POST", headers: json, body: JSON.stringify({ token }) })

/**
 * Connect from the console: GitHub returns to /github/callback, then back to `returnTo`. Without `account` another
 * GitHub account is added; with it (its id) that one is installed or connected again.
 */
export const startConnect = (returnTo: string, account?: string) =>
  leaveWith(
    api<Data<"/v1/github/oauth/start", "post">>("github/oauth/start", {
      method: "POST",
      headers: json,
      body: JSON.stringify({ return_to: returnTo, account_id: account }),
    }),
    account,
  )

/**
 * Leaves for GitHub: its authorization or, for an account without the Paperboat app (`install_required`), the app's
 * installation. The server picks which.
 */
export const useGitHubConnect = (returnTo: string) =>
  useMutation({
    mutationFn: (account?: string) => startConnect(returnTo, account),
    onSuccess: ({ authorization_url }) => window.location.assign(authorization_url),
  })

/** Refusals that are about the GitHub account just chosen: it is not connected. */
const refusedAccount = new Set(["github_scope_denied", "github_identity_conflict"])

/**
 * Finishes a connect started here or approved for `pb`; no code means it was declined on GitHub. The code works once, so a repeated callback (a reload, or one whose first
 * answer never arrived) is refused although the account is connected: an account connected since this tab left for
 * GitHub is the answer. The person's earlier accounts are not.
 */
export async function finishConnect(code: string, state: string): Promise<GitHubConnection> {
  try {
    return await exchangeCode(code, state)
  } catch (error) {
    if (!code || !(error instanceof ApiError) || refusedAccount.has(error.code)) throw error
    const started = startedConnect()
    const status = started ? await api<GitHubStatus>("github/status").catch(() => null) : null
    const account = status?.accounts.find(
      (each) => !each.reconnect_required && each.last_validated_at !== started?.validated[each.id],
    )
    if (status && account) return { ...status, connected_account_id: account.id }
    throw error
  }
}

/** The callback's one request. It sends the code by itself once: focus, reconnect and remount never send it again. */
export const githubCallbackQuery = (code: string, state: string) =>
  queryOptions({
    queryKey: ["github-callback", state],
    queryFn: () => finishConnect(code, state),
    retry: false,
    retryOnMount: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    staleTime: Infinity,
  })

/** Read directly: a 401 here is GitHub refusing the code (github_oauth_failed), not an ended session. */
async function exchangeCode(code: string, state: string) {
  const response = await send("/api/v1/github/oauth/callback", {
    method: "POST",
    headers: { ...json, accept: "application/json" },
    body: JSON.stringify({ code, state }),
  })
  const body = await readAnswer<GitHubConnection>(response)
  if (!response.ok || !body?.data)
    throw refusal(response, body?.error, { code: "provider_unavailable", message: "GitHub is unavailable." })
  return checked("POST", "github/oauth/callback", body.data, response)
}

/** Connects the account an access token belongs to (`GitHubStatus.token_url`); `link` completes that pb request with it. */
export const connectToken = (token: string, link?: { id: string; token: string }) =>
  api<Data<"/v1/github/accounts", "post">>("github/accounts", {
    method: "POST",
    headers: json,
    body: JSON.stringify({ token, link_id: link?.id, link_token: link?.token }),
  })

export const disconnectGitHub = (account: string) =>
  api<GitHubStatus>(`github/accounts/${encodeURIComponent(account)}`, { method: "DELETE" })

/** What went wrong, for /github/callback and the review errors. */
export const githubErrors: Record<string, string> = {
  github_scope_denied: "GitHub didn’t grant the access Paperboat needs to read and write your config repository.",
  github_identity_conflict: "This GitHub account is already connected to another Paperboat account.",
  github_oauth_failed: "GitHub couldn’t confirm the connection.",
  github_link_expired: "This connection request expired.",
  github_link_used: "This connection request was already approved or cancelled.",
  github_link_other_account: "This request is for another Paperboat account. Sign in with the account that ran pb.",
  oauth_state_failed: "This sign-in didn’t start in this browser, or it took too long.",
  access_denied: "You declined on GitHub.",
  github_link_unavailable: "This link isn’t valid anymore; pb may have started a newer request.",
}
