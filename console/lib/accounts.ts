"use client"

import { keepPreviousData, queryOptions } from "@tanstack/react-query"
import { api, offsetPage, checked, send, unavailable, type Data } from "@/lib/api"
import { providerPage } from "@/lib/provider-page"
import type { PasskeyServer } from "@/components/passkey-list"
import type { ProofValue } from "@/components/proof-fields"
import type { PasskeyList } from "@/lib/passkeys"
import { readAnswer, refusal } from "@/lib/request"
import { safeReturnPath, userCodeOf } from "@/lib/return-path"

// Accounts of a server that has its own (features: own_accounts): passwords, one-time links, a second factor,
// sign-in providers and where you are signed in.

export type SignInOptions = Data<"/v1/auth/options">
export type SignInResult = Data<"/v1/auth/password/sign-in", "post">
export type SignInState = SignInResult["state"]
export type LinkInfo = Data<"/v1/auth/links/inspect", "post">
export type SignInMethods = Data<"/v1/auth/methods">
export type SignInSession = Data<"/v1/auth/sessions">["items"][number]
export type FactorSetup = Data<"/v1/auth/second-factor/setup", "post">
export type FactorConfirmed = Data<"/v1/auth/second-factor/setup/confirm", "post">
export type RecoveryCodes = Data<"/v1/auth/second-factor/recovery-codes", "post">

/** What a refusal means to the person; a code without its own words shows the server's sentence. */
const refusals: Record<string, string> = {
  address_not_allowed: "Sign-in is not allowed from your network.",
  password_sign_in_off: "Password sign-in is off.",
  approval_pending: "An admin of this server has to let you in.",
  registrations_full: "This server takes no new accounts for now. Try again later.",
  registrations_off: "Registrations are off. Ask for an invitation.",
  not_on_registration_list:
    "This email isn’t on the invite list for this server. Ask the server admin for an invitation.",
  password_common: "This password is too common. Choose another.",
  mail_off: "This server can’t send email. Ask your server admin for a password reset link.",
  link_invalid: "This link does not work. Ask for a new one.",
  link_expired: "This link has expired. Ask for a new one.",
  wrong_code: "Wrong code.",
  reauthentication_required: "Sign in again first, then try once more.",
  passkey_refused: "This passkey wasn’t accepted. Sign in another way.",
  passkey_unknown: "This passkey wasn’t accepted. Sign in another way.",
  sign_in_expired: "This sign-in took too long. Start again.",
  provider_refused: "The provider refused the sign-in.",
  email_belongs_to_account:
    "An account already uses this email. Sign in with your password, then connect this provider in Account.",
  provider_email_unconfirmed:
    "The provider has not confirmed your email address. Confirm it there and try again, or ask your admin to trust this provider’s addresses.",
  provider_unreachable: "The sign-in provider did not answer. Try again, or tell your admin.",
  unauthenticated: "Your sign-in has ended. Sign in again.",
  csrf_failed: "This page is out of date. Reload it and try again.",
  origin_failed: "This page is not at your server’s own address. Open that address and try again.",
  not_found: "This no longer exists. Reload the page.",
  last_sign_in_method: "This is your only way to sign in.",
  second_factor_required: "Your admin requires a second factor.",
  second_factor_on: "A second factor is already set up.",
}

/** Where this sign-in is headed: the page's own address says it, or what was kept while the provider's page was open. */
const headedFor = () =>
  window.location.pathname.startsWith("/login/provider/")
    ? afterProvider()
    : safeReturnPath(new URLSearchParams(window.location.search).get("return_to"))

/**
 * A sign-in request. It names the `pb` or phone sign-in that opened the page, so that this one hears when the account still
 * waits for an admin. Unlike `api()`, a 401 here is an answer (a wrong password), not an ended session that sends the
 * page away.
 */
export async function accountCall<T>(
  method: "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  body?: object,
): Promise<T> {
  const code = userCodeOf(headedFor())
  const response = await send(`/api/v1/auth/${path}`, {
    method,
    headers: {
      accept: "application/json",
      ...(body && { "content-type": "application/json" }),
      ...(code && { "paperboat-user-code": code }),
    },
    body: body && JSON.stringify(body),
  })
  if (response.status === 204) return undefined as T
  const answer = await readAnswer<T>(response)
  if (!response.ok || !answer) throw refusal(response, answer?.error, unavailable, refusals)
  return checked(method, `auth/${path}`, answer.data as T, response)
}

export const signInOptionsQuery = queryOptions({
  queryKey: ["sign-in-options"],
  queryFn: ({ signal }) => api<SignInOptions>("auth/options", { signal }),
})

export const signInMethodsQuery = queryOptions({
  queryKey: ["sign-in-methods"],
  queryFn: ({ signal }) => api<SignInMethods>("auth/methods", { signal }),
})

export const signInPasskeysQuery = queryOptions({
  queryKey: ["sign-in-passkeys"],
  queryFn: ({ signal }) => api<PasskeyList>("auth/passkeys", { signal }),
})

const passkey = (id: string) => `passkeys/${encodeURIComponent(id)}`
export const passkeyServer: PasskeyServer = {
  start: (proof) => accountCall("POST", "passkeys/start", proof),
  add: (credential) => accountCall("POST", "passkeys", { credential }),
  rename: (id, name) => accountCall("PATCH", passkey(id), { name }),
  remove: (id) => accountCall("DELETE", passkey(id)),
}

export const signInSessionsPageSize = 10

export const signInSessionsQuery = (page: number) =>
  queryOptions({
    queryKey: ["sign-in-sessions", page],
    queryFn: ({ signal }) => offsetPage<SignInSession>("auth/sessions", page, signal, signInSessionsPageSize),
    placeholderData: keepPreviousData,
  })

const afterKey = "pb-after-sign-in"

/**
 * Leaves for the provider's own page. `after` is where the console goes once it is back; `proof` goes with "connect".
 */
export async function startProvider(
  providerId: string,
  purpose: "sign_in" | "connect",
  after: string,
  proof?: ProofValue,
) {
  const { url } = await accountCall<{ url: string }>("POST", `providers/${encodeURIComponent(providerId)}/start`, {
    purpose,
    ...proof,
  })
  const page = providerPage(url)
  sessionStorage.setItem(afterKey, after)
  window.location.assign(page)
}

/** Where a provider sign-in was headed when it left. */
export const afterProvider = () => safeReturnPath(sessionStorage.getItem(afterKey)) ?? "/"
