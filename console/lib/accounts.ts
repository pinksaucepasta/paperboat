"use client"

import { queryOptions } from "@tanstack/react-query"
import { ApiError, api, checked, send, type Data } from "@/lib/api"
import { traceFrom } from "@/lib/error-reference"
import { safeReturnPath } from "@/lib/return-path"

// Accounts of a server that has its own (features: own_accounts): passwords, one-time links, a second factor,
// sign-in providers and where you are signed in.

export type SignInOptions = Data<"/v1/auth/options">
export type SignInResult = Data<"/v1/auth/password/sign-in", "post">
export type SignInState = SignInResult["state"]
export type LinkInfo = Data<"/v1/auth/links/inspect", "post">
export type SignInMethods = Data<"/v1/auth/methods">
export type SignInSession = Data<"/v1/auth/sessions">[number]
export type FactorSetup = Data<"/v1/auth/second-factor/setup", "post">
export type RecoveryCodes = Data<"/v1/auth/second-factor/recovery-codes", "post">

/** What a refusal means to the person; a code without its own words shows the server's sentence. */
const refusals: Record<string, string> = {
  address_not_allowed: "Sign-in is not allowed from your network.",
  password_sign_in_off: "Password sign-in is off.",
  registrations_off: "Registrations are off. Ask for an invitation.",
  not_on_registration_list: "You cannot sign up with this address. Ask for an invitation.",
  password_common: "This password is too common. Choose another.",
  mail_off: "Mail is off. Ask your admin for a reset link.",
  link_invalid: "This link does not work. Ask for a new one.",
  link_expired: "This link has expired. Ask for a new one.",
  wrong_code: "Wrong code.",
  sign_in_expired: "This sign-in took too long. Start again.",
  provider_refused: "The provider refused the sign-in.",
  email_belongs_to_account:
    "This email has an account. Sign in with its password, then connect the provider under Account.",
  provider_email_unconfirmed:
    "The provider has not confirmed your email address. Confirm it there and try again, or ask your admin to trust this provider's addresses.",
  provider_unreachable: "The sign-in provider did not answer. Try again, or tell your admin.",
  unauthenticated: "Your sign-in has ended. Sign in again.",
  csrf_failed: "This page is out of date. Reload it and try again.",
  origin_failed: "This page is not at your server's own address. Open that address and try again.",
  not_found: "This no longer exists. Reload the page.",
  last_sign_in_method: "This is your only way to sign in.",
  second_factor_required: "Your admin requires a second factor.",
  second_factor_on: "A second factor is already set up.",
}

/**
 * A sign-in request. Unlike `api()`, a 401 here is an answer (a wrong password), not an ended session that sends the
 * page away.
 */
export async function accountCall<T>(method: "POST" | "PUT" | "DELETE", path: string, body?: object): Promise<T> {
  const response = await send(`/api/v1/auth/${path}`, {
    method,
    headers: { accept: "application/json", ...(body && { "content-type": "application/json" }) },
    body: body && JSON.stringify(body),
  })
  if (response.status === 204) return undefined as T
  const parsed = (await response.json().catch(() => null)) as {
    data?: T
    error?: { code?: string; message?: string; support_reference?: string }
  } | null
  if (!response.ok || !parsed) {
    const code = parsed?.error?.code ?? "unavailable"
    throw new ApiError(
      response.status,
      code,
      refusals[code] ?? parsed?.error?.message ?? "Paperboat is temporarily unavailable.",
      undefined,
      undefined,
      traceFrom(response, parsed?.error),
    )
  }
  return checked(method, `auth/${path}`, parsed.data as T, response)
}

export const signInOptionsQuery = queryOptions({
  queryKey: ["sign-in-options"],
  queryFn: ({ signal }) => api<SignInOptions>("auth/options", { signal }),
})

export const signInMethodsQuery = queryOptions({
  queryKey: ["sign-in-methods"],
  queryFn: ({ signal }) => api<SignInMethods>("auth/methods", { signal }),
})

export const signInSessionsQuery = queryOptions({
  queryKey: ["sign-in-sessions"],
  queryFn: ({ signal }) => api<SignInSession[]>("auth/sessions", { signal }),
})

const afterKey = "pb-after-sign-in"

/**
 * Leaves for the provider's own page. `after` is where the console goes once it is back; only an address a browser
 * can safely follow is taken.
 */
export async function startProvider(providerId: string, purpose: "sign_in" | "connect", after: string) {
  const { url } = await accountCall<{ url: string }>("POST", `providers/${encodeURIComponent(providerId)}/start`, {
    purpose,
  })
  const target = new URL(url)
  if (target.protocol !== "https:" && target.protocol !== "http:")
    throw new ApiError(502, "invalid_response", "The provider's address is not a web address.")
  sessionStorage.setItem(afterKey, after)
  window.location.assign(target.toString())
}

/** Where a provider sign-in was headed when it left. */
export const afterProvider = () => safeReturnPath(sessionStorage.getItem(afterKey)) ?? "/"
