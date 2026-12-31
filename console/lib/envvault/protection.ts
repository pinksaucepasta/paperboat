"use client"

import { api, ApiError, type Me } from "@/lib/api"
import { lockVault, vaultCrypto } from "@/lib/envvault/crypto"
import { readPasskeys, type VaultPasskey } from "@/lib/envvault/passkeys"
import { currentVault, readVault, vaultIssuer, type Vault } from "@/lib/envvault/vault"

/*
 * Vault setup, password change and the recovery code in the browser: `pb env init`,
 * `password`, `recovery` and `recover` with the CLI's own envelopes (the vault WASM). The password
 * and the codes stay in the worker; the server only receives the sealed vault. A code is shown
 * before anything is published, so a closed tab never leaves a vault protected by a code nobody saw.
 */

const json = { "content-type": "application/json" }
const path = "environment-vault?workspace=personal"

/** A sealed vault to publish, with the passkeys its new password was wrapped for. */
type StagedVault = { envelope: string; passkeys?: Pick<VaultPasskey, "id" | "wrapped_key">[] }

/** A new recovery code, to show before it is used. */
export const newRecoveryCode = () => vaultCrypto<{ code: string }>({ action: "recovery-code" }).then((r) => r.code)

/** Whether the unlocked vault can also be opened with a recovery code. */
export async function recoveryEnabled(): Promise<boolean> {
  const vault = await currentVault()
  return (await vaultCrypto<{ recovery_enabled: boolean }>({ action: "status", vault })).recovery_enabled
}

const passkeysChanged = (error: unknown) => error instanceof ApiError && error.code === "vault_passkeys_changed"

/**
 * Publishes a sealed vault and opens it. A lost response may still have committed it; any other
 * failure drops the browser's keys, so nothing half-changed stays open. Only a password that misses a
 * passkey added meanwhile leaves them: the server took nothing, and it can be made again.
 */
export async function publish(staged: StagedVault): Promise<void> {
  let state: Vault
  try {
    state = await api<Vault>(path, {
      method: "PUT",
      headers: json,
      body: JSON.stringify({
        envelope: staged.envelope,
        passkeys: staged.passkeys?.map(({ id, wrapped_key }) => ({ id, wrapped_key })),
      }),
    })
  } catch (error) {
    if (passkeysChanged(error)) {
      await vaultCrypto({ action: "refused" })
      throw error
    }
    const committed = await readVault().catch(() => null)
    if (committed?.envelope !== staged.envelope) {
      lockVault()
      if (error instanceof ApiError && (error.status === 409 || error.status === 412)) {
        throw new Error("The vault changed on another machine. Reload and try again.")
      }
      throw error
    }
    state = committed
  }
  await vaultCrypto({ action: "commit", vault: state })
}

/** Creates the vault with a password and a recovery code the caller has shown. */
export async function setUpVault(password: string, code: string): Promise<void> {
  const [issuer, me] = await Promise.all([vaultIssuer(), api<Me>("me")])
  const staged = await vaultCrypto<{ envelope: string }>({
    action: "initialize",
    vault: { issuer, account_id: me.id },
    password,
    code,
  })
  await publish(staged)
}

/** A new password for the vault and every passkey; made once more when a passkey was added meanwhile. */
async function publishPassword(request: Record<string, unknown>): Promise<void> {
  const attempt = async () => {
    const [vault, { passkeys }] = await Promise.all([currentVault(), readPasskeys()])
    await publish(await vaultCrypto<StagedVault>({ action: "password", ...request, vault, passkeys }))
  }
  await attempt().catch((error: unknown) => {
    if (!passkeysChanged(error)) throw error
    return attempt()
  })
}

/** Replaces the password of the unlocked vault. Its passkeys go on opening it. */
export const changePassword = (password: string) => publishPassword({ password })

/** Enables or replaces the recovery code with one the caller has shown; an empty code turns recovery off. */
export async function replaceRecoveryCode(code: string): Promise<void> {
  const vault = await currentVault()
  await publish(await vaultCrypto<{ envelope: string }>({ action: "recovery", vault, code }))
}

/**
 * After `unlockVault(code, "recovery")`: a new password and a new recovery code in one vault version,
 * like `pb env recover`. The old code stops working; the passkeys stay.
 */
export const recoverVault = (password: string, code: string) =>
  publishPassword({ password, enable_recovery: true, code })
