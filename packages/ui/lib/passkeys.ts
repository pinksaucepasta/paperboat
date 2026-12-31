"use client"

import { useSyncExternalStore } from "react"
import { ApiError } from "@/lib/api-error"

/*
 * The browser's side of passkeys, for the console and the admin panel: options and answers travel as WebAuthn's own JSON.
 * They are converted here and not with the browser's parse…FromJSON and toJSON: those are missing in browsers still in use
 * and in the credentials some password managers hand out, and toJSON would send the PRF result, which opens the vault.
 */

export type PasskeyList = {
  user_handle: string
  passkeys: { id: string; name: string; created_at: string; last_used_at: string | null }[]
  maximum: number
}
/** What the server sends to make a passkey, or to sign in with one. */
export type CreationOptions = {
  challenge: string
  rp: { id: string; name: string }
  user: { id: string; name: string; displayName: string }
  [key: string]: unknown
}
export type RequestOptions = { challenge: string; rpId: string; [key: string]: unknown }
/** With a finished sign-in: the passkeys that work, and what to make a first one with. */
export type AfterSignIn = { user_handle: string; accepted: string[]; offer?: CreationOptions }
/** The browser's answer. */
export type PasskeyAnswer = {
  id: string
  rawId: string
  type: "public-key"
  authenticatorAttachment?: string
  clientExtensionResults: Record<string, never>
  response: Record<string, unknown>
}

/** Whether passkeys work here: not without WebAuthn (or HTTPS), and at an IP address, which no passkey can belong to. */
export const passkeysWork = () => typeof PublicKeyCredential !== "undefined" && !/^[\d.]+$|:/.test(location.hostname)
/** The same for a page; while the server draws it, yes, so that nothing appears late. */
export const usePasskeysWork = () =>
  useSyncExternalStore(
    () => () => {},
    passkeysWork,
    () => true,
  )
/** Whether this device can keep a passkey itself: only then is one offered to somebody who did not ask. */
export const canOfferPasskey = async () =>
  passkeysWork() && (await PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable().catch(() => false))

export const fromId = (id: string) =>
  Uint8Array.from(atob(id.replaceAll("-", "+").replaceAll("_", "/")), (c) => c.charCodeAt(0))
const toId = (raw: ArrayBuffer) =>
  btoa(String.fromCharCode(...new Uint8Array(raw)))
    .replaceAll("+", "-")
    .replaceAll("/", "_")
    .replaceAll("=", "")
const listed = (credentials: unknown) =>
  (credentials as { id: string; type: "public-key" }[] | undefined)?.map((each) => ({ ...each, id: fromId(each.id) }))

/** The browser's own prompt; undefined when the person closed it or let it run out. */
export async function prompt(ask: Promise<Credential | null>): Promise<PublicKeyCredential | undefined> {
  try {
    return ((await ask) as PublicKeyCredential | null) ?? undefined
  } catch (error) {
    if (error instanceof DOMException && ["NotAllowedError", "AbortError"].includes(error.name)) return undefined
    throw error
  }
}

const answer = (made: PublicKeyCredential, response: Record<string, unknown>): PasskeyAnswer => ({
  id: made.id,
  rawId: made.id,
  type: "public-key",
  ...(made.authenticatorAttachment && { authenticatorAttachment: made.authenticatorAttachment }),
  clientExtensionResults: {},
  response: { clientDataJSON: toId(made.response.clientDataJSON), ...response },
})

/** Makes a passkey; undefined when the person closed the prompt. */
export async function createPasskey(options: CreationOptions): Promise<PasskeyAnswer | undefined> {
  const made = await prompt(
    navigator.credentials.create({
      publicKey: {
        ...options,
        challenge: fromId(options.challenge),
        user: { ...options.user, id: fromId(options.user.id) },
        excludeCredentials: listed(options.excludeCredentials),
      } as unknown as PublicKeyCredentialCreationOptions,
    }),
  ).catch((error: unknown) => {
    // Solved by the person, so without a reference for support, like a refusal of the server.
    if (error instanceof DOMException && error.name === "InvalidStateError")
      throw new ApiError(422, "passkey_here", "This device already has a passkey for your account.")
    throw error
  })
  if (!made) return undefined
  const response = made.response as AuthenticatorAttestationResponse
  return answer(made, {
    attestationObject: toId(response.attestationObject),
    transports: response.getTransports?.() ?? [],
  })
}

/** Asks for a passkey of this site: in a prompt, or (`autofill`) among the suggestions of the email field. */
export async function askPasskey(options: RequestOptions, autofill?: AbortSignal): Promise<PasskeyAnswer | undefined> {
  const used = await prompt(
    navigator.credentials.get({
      ...(autofill && { mediation: "conditional" as const, signal: autofill }),
      publicKey: {
        ...options,
        challenge: fromId(options.challenge),
        allowCredentials: listed(options.allowCredentials),
      } as unknown as PublicKeyCredentialRequestOptions,
    }),
  )
  if (!used) return undefined
  const response = used.response as AuthenticatorAssertionResponse
  return answer(used, {
    authenticatorData: toId(response.authenticatorData),
    signature: toId(response.signature),
    ...(response.userHandle && { userHandle: toId(response.userHandle) }),
  })
}

/** What tidies the password manager, where the browser has it. */
const signals = () =>
  PublicKeyCredential as unknown as {
    signalAllAcceptedCredentials?: (of: {
      rpId: string
      userId: string
      allAcceptedCredentialIds: string[]
    }) => Promise<void>
    signalUnknownCredential?: (of: { rpId: string; credentialId: string }) => Promise<void>
  }

/** Tells the password manager which passkeys of the person still work, so it stops offering removed ones. */
export function signalAccepted(userId: string, accepted: string[]) {
  if (!passkeysWork()) return
  void signals()
    .signalAllAcceptedCredentials?.({ rpId: location.hostname, userId, allAcceptedCredentialIds: accepted })
    .catch(() => {})
}

/** The same after a sign-in with a passkey that the server says it does not know. */
export function signalUnknown(error: unknown, credentialId: string) {
  if (!(error instanceof ApiError) || error.code !== "passkey_unknown") return
  void signals()
    .signalUnknownCredential?.({ rpId: location.hostname, credentialId })
    .catch(() => {})
}
