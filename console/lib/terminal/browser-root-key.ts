import type { BrowserTerminalAPI } from "./browser-terminal-wasm"
export type RootPin = {
  version: 1
  ownerAccountID: string
  rootKeyID: string
  publicKey: string
  fingerprint: string
}

export async function verifyTicketKey(
  api: BrowserTerminalAPI,
  ownerAccountID: string,
  publicKey: string,
  fingerprint: string,
  keyID: string,
): Promise<RootPin> {
  if (!ownerAccountID || !/^[0-9a-f]{64}$/.test(fingerprint))
    throw new Error("The machine key in the terminal ticket is invalid.")
  const inspected = await api.inspectRoot(publicKey)
  if ("error" in inspected) throw new Error(inspected.message)
  const computed = inspected.fingerprint
  if (computed !== fingerprint || inspected.root_key_id !== keyID)
    throw new Error("The terminal ticket’s machine key does not match its fingerprint.")
  return {
    version: 1,
    ownerAccountID,
    rootKeyID: inspected.root_key_id,
    publicKey,
    fingerprint: computed,
  }
}

/** The connections without a terminal of their own; the Go module accepts these modes (validConnectionMode). */
export const channelModes = ["inspector", "recording", "machine"] as const

/** The worker's connect config of every connection: where it goes, whose key it trusts, and its terminal or its mode. */
export const connectConfig = (
  url: string,
  subprotocols: string[],
  machineId: string,
  pin: RootPin,
  use:
    | { mode: (typeof channelModes)[number] }
    | {
        terminal_session_id: string
        terminal_name?: string
        role: string
        from_sequence: string
        at_live_boundary: boolean
      },
) => ({
  url,
  subprotocols,
  owner_account_id: pin.ownerAccountID,
  machine_id: machineId,
  root_key_id: pin.rootKeyID,
  root_public_key: pin.publicKey,
  root_fingerprint: pin.fingerprint,
  ...use,
})

/** The worker's identity-verified event names the pinned machine: its account (the machine's own, which on a
 *  team-owned machine is not the shell owner), the expected machine and the pinned root key. */
export function identityMatchesPin(
  event: { owner_account_id?: string; machine_id?: string; root_key_id?: string },
  machineId: string,
  pin: RootPin,
): boolean {
  return (
    event.owner_account_id === pin.ownerAccountID &&
    event.machine_id === machineId &&
    event.root_key_id === pin.rootKeyID
  )
}
