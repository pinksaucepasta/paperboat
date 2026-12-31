"use client"

import { queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useSyncExternalStore } from "react"
import { api, ApiError, useApiQuery, type Me, type Schemas } from "@/lib/api"
import { vaultCrypto } from "@/lib/envvault/crypto"
import { currentVault, unlockVault } from "@/lib/envvault/vault"
import { fromId, passkeysWork, prompt } from "@/lib/passkeys"

/*
 * Passkeys that open the vault in this console, beside the password. A passkey's PRF extension returns the same 32 bytes at
 * every use, to this site alone; the vault worker derives a key from them that wraps what the password opens the vault
 * with (cli/internal/environmente2ee/vault_passkey.go). Neither those bytes nor the password reach the server.
 *
 * On a server with its own accounts it is one of the passkeys that sign in, never a second one for the same site. On our
 * cloud, where WorkOS keeps those, it is a passkey of its own.
 */

export type VaultPasskeys = Schemas["EnvironmentVaultPasskeys"]
export type VaultPasskey = VaultPasskeys["passkeys"][number]
type Wrapped = Pick<VaultPasskey, "id" | "salt" | "public_key" | "signature" | "wrapped_key">
/** A passkey that has opened the vault once here, and is not saved yet. */
export type NewPasskey = Wrapped & { document_id: string; transports: string[]; name: string }

export const maximumPasskeys = 5
const path = "environment-vault/passkeys"
const personal = "workspace=personal"
const one = (id: string) => `${path}/${encodeURIComponent(id)}`
const json = { "content-type": "application/json" }

export const readPasskeys = (signal?: AbortSignal) =>
  api<VaultPasskeys>(`${path}?${personal}`, { signal }).then(remembered)
export const passkeysQuery = queryOptions({
  queryKey: ["env-vault-passkeys"],
  queryFn: ({ signal }) => readPasskeys(signal),
  staleTime: 60_000,
})

/** The account's passkeys. `known`: whether it has any, said by this browser's last answer until the server's is here. */
export function useVaultPasskeys(enabled = true) {
  const query = useApiQuery({ ...passkeysQuery, enabled })
  const hinted = useSyncExternalStore(
    () => () => {},
    hint,
    () => false,
  )
  // A list that can't be read opens nothing: then the password is the way.
  return { ...query, known: query.data ? query.data.passkeys.length > 0 : hinted && !query.isError }
}
const knownKey = "pb-vault-passkeys"
function hint() {
  try {
    return localStorage.getItem(knownKey) !== null
  } catch {
    return false
  }
}
function remembered(answer: VaultPasskeys) {
  try {
    if (answer.passkeys.length > 0) localStorage.setItem(knownKey, "1")
    else localStorage.removeItem(knownKey)
  } catch {
    // The button then comes with the server's answer.
  }
  return answer
}

/**
 * Whether this browser can open the vault with a passkey: "yes" when it says so, "maybe" when it cannot tell, "no" without
 * WebAuthn or PRF, or at an IP address, which no passkey can belong to.
 */
export async function passkeySupport(): Promise<"yes" | "maybe" | "no"> {
  if (!passkeysWork()) return "no"
  const told = PublicKeyCredential as unknown as { getClientCapabilities?: () => Promise<Record<string, boolean>> }
  const prf = (await told.getClientCapabilities?.().catch(() => undefined))?.["extension:prf"]
  return prf === undefined ? "maybe" : prf ? "yes" : "no"
}
export const usePasskeySupport = () =>
  useQuery({ queryKey: ["passkey-support"], queryFn: passkeySupport, staleTime: Infinity }).data

/** A change of the passkeys, whose answer is all of them. */
export function usePasskeyChange<V = void>(change: (variables: V) => Promise<VaultPasskeys>, done?: () => void) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: change,
    onSuccess: async (passkeys) => {
      await client.cancelQueries({ queryKey: passkeysQuery.queryKey }) // one asked before the change
      client.setQueryData(passkeysQuery.queryKey, passkeys)
      done?.()
    },
  })
}

const change = (at: string, method: string, body?: unknown) =>
  api<VaultPasskeys>(`${at}?${personal}`, {
    method,
    ...(body !== undefined && { headers: json, body: JSON.stringify(body) }),
  }).then(remembered)
export const savePasskey = (passkey: NewPasskey) => change(path, "POST", passkey)
export const renamePasskey = (id: string, name: string) => change(one(id), "PATCH", { name })
export const removePasskey = (id: string) => change(one(id), "DELETE")
/** "Not now": no browser offers this account a passkey again. */
export const answerPasskeyOffer = () => change("environment-vault/passkey-offer/answer", "POST")

/** What every passkey is asked for: the same for all, since each answers with bytes of its own. */
const evaluate = { eval: { first: new TextEncoder().encode("paperboat.environment.vault-passkey/v1") } }
const random = () => crypto.getRandomValues(new Uint8Array(32))
const text = (raw: Uint8Array) => btoa(String.fromCharCode(...raw))

/** What the person can solve themselves: shown without a reference for support, like a refusal of the server. */
const refusal = (message: string) => new ApiError(422, "vault_passkey_refused", message)

/** The passkey's 32 bytes, as base64, when it gave them. A password manager's extension may answer with a plain array. */
function valueOf(credential: PublicKeyCredential): string | undefined {
  const first: unknown = credential.getClientExtensionResults().prf?.results?.first
  if (!first) return undefined
  const raw = ArrayBuffer.isView(first)
    ? new Uint8Array(first.buffer, first.byteOffset, first.byteLength)
    : new Uint8Array(first as ArrayBuffer)
  return raw.length === 32 ? text(raw) : undefined
}

const ask = (passkeys: { id: string; transports: string[] }[]) =>
  prompt(
    navigator.credentials.get({
      publicKey: {
        challenge: random(),
        allowCredentials: passkeys.map(({ id, transports }) => ({
          type: "public-key",
          id: fromId(id),
          transports: transports as AuthenticatorTransport[],
        })),
        userVerification: "required",
        extensions: { prf: evaluate },
      },
    }),
  )

/** "Mac", "Windows", "Security key": what the person would call it, and "Mac 2" for the second. */
export function passkeyName(taken: string[], attachment: string | null, transports: string[], ua: string): string {
  const systems = ["iPhone", "iPad", "Android", "CrOS", "Mac", "Windows", "Linux"]
  const system = systems.find((name) => ua.includes(name))
  const name =
    attachment === "cross-platform"
      ? transports.includes("hybrid")
        ? "Phone"
        : "Security key"
      : system === "CrOS"
        ? "Chromebook"
        : (system ?? "Passkey")
  for (let i = 1; ; i++) {
    const candidate = i === 1 ? name : `${name} ${i}`
    if (!taken.includes(candidate)) return candidate
  }
}

/** Refuses a wrong password before the browser asks for anything. */
export async function checkPassword(password: string) {
  const vault = await currentVault()
  await vaultCrypto({ action: "password-check", vault, password })
}

/** Lets one of the person's sign-in passkeys open the vault too, under the name it has; undefined after a closed prompt. */
export async function sharePasskey(
  password: string,
  signIn: { id: string; name: string }[],
): Promise<VaultPasskeys | undefined> {
  const vault = await currentVault()
  const answer = await ask(signIn.map(({ id }) => ({ id, transports: [] })))
  if (!answer) return undefined
  const prf = valueOf(answer)
  if (!prf) throw refusal("This passkey can’t unlock your vault. Add another one in Account, then use that.")
  const wrapped = await vaultCrypto<Wrapped>({
    action: "passkey-add",
    vault,
    password,
    passkey: { id: answer.id },
    prf,
  })
  const name = signIn.find(({ id }) => id === answer.id)?.name ?? "Passkey"
  return savePasskey({ ...wrapped, document_id: vault.document_id, transports: [], name })
}

/**
 * Makes a passkey and proves that it opens the vault. Nothing is saved yet (`savePasskey`). Undefined when the person
 * closed the browser's prompt.
 */
export async function makePasskey(password: string): Promise<NewPasskey | undefined> {
  const [vault, me, { passkeys }] = await Promise.all([currentVault(), api<Me>("me"), readPasskeys()])
  const user = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(`${vault.issuer} ${me.id}`))
  const made = await prompt(
    navigator.credentials.create({
      publicKey: {
        challenge: random(),
        rp: { id: location.hostname, name: "Paperboat ENV" },
        // The password manager lists it beside the sign-in's passkey, so the name says what it is for.
        user: { id: user, name: `${me.email} (Paperboat ENV)`, displayName: "Paperboat ENV" },
        pubKeyCredParams: [-7, -8, -257].map((alg) => ({ type: "public-key" as const, alg })),
        excludeCredentials: passkeys.map(({ id }) => ({ type: "public-key", id: fromId(id) })),
        authenticatorSelection: { residentKey: "required", requireResidentKey: true, userVerification: "required" },
        extensions: { prf: evaluate },
      },
    }),
  ).catch((error: unknown) => {
    if (error instanceof DOMException && error.name === "InvalidStateError")
      throw refusal("This device already has a passkey for your vault.")
    throw error
  })
  if (!made) return undefined
  const response = made.response as AuthenticatorAttestationResponse
  const transports = (response.getTransports?.() ?? []).filter((name) => /^[a-z-]{1,16}$/.test(name)).slice(0, 8)
  let prf = valueOf(made)
  // Older systems and security keys give the value only at a sign-in.
  if (!prf && made.getClientExtensionResults().prf?.enabled !== false) {
    const answer = await ask([{ id: made.id, transports }])
    if (!answer) return undefined
    prf = valueOf(answer)
  }
  if (!prf) throw refusal("This passkey can’t unlock your vault. Try your device’s own passkey or a security key.")
  const wrapped = await vaultCrypto<Wrapped>({ action: "passkey-add", vault, password, passkey: { id: made.id }, prf })
  const name = passkeyName(
    passkeys.map((passkey) => passkey.name),
    made.authenticatorAttachment,
    transports,
    navigator.userAgent,
  )
  return { ...wrapped, document_id: vault.document_id, transports, name }
}

/** Opens the vault with one of the account's passkeys; false when the person closed the browser's prompt. */
export async function unlockWithPasskey(passkeys: VaultPasskey[]): Promise<boolean> {
  const answer = await ask(passkeys)
  if (!answer) return false
  const prf = valueOf(answer)
  // As it is now: it may have been removed, or wrapped for a new password, since the card was shown.
  const passkey = (await readPasskeys()).passkeys.find(({ id }) => id === answer.id)
  if (!passkey) throw refusal("This passkey was removed from your vault. Enter your password.")
  if (!prf) throw refusal("This passkey can’t unlock your vault in this browser. Enter your password.")
  await unlockVault({ passkey, prf })
  void change(`${one(passkey.id)}/used`, "POST").catch(() => {}) // only its "last used"
  return true
}
