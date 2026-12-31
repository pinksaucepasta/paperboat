"use client"

import { useSyncExternalStore } from "react"
import { api, ApiError, type Data, type Me, type Schemas } from "@/lib/api"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import {
  currentVault,
  readScope,
  readTeam,
  recipients,
  sendKey,
  type EnvScope,
  type Recipient,
  type Team,
} from "@/lib/envvault/vault"

/*
 * New machines get the keys of the places they may have by themselves while the variables are unlocked here. Who may is
 * the server's list; the engine refuses anyone else. A machine that waits for a team's approval is left out.
 */

/** Machine and place already tried since the unlock: a failure is not tried again until someone asks. */
const tried = new Set<string>()
/** Why a machine was not given everything. */
const failures = new Map<string, Error>()
const listeners = new Set<() => void>()
let running: Promise<unknown> = Promise.resolve()

function setFailure(machine: string, error?: Error) {
  if (error) failures.set(machine, error)
  else if (!failures.delete(machine)) return
  listeners.forEach((listener) => listener())
}

const subscribe = (listener: () => void) => {
  listeners.add(listener)
  return () => listeners.delete(listener)
}
export const useDeliveryFailure = (machine: string) =>
  useSyncExternalStore(
    subscribe,
    () => failures.get(machine),
    () => undefined,
  )

subscribeVaultLock(() => {
  if (vaultUnlocked()) return
  tried.clear()
  for (const machine of [...failures.keys()]) setFailure(machine)
})

const attempt = (scope: EnvScope, r: Recipient) =>
  [
    scope.workspace,
    scope.kind,
    scope.machine,
    r.machine_id,
    r.installation_generation,
    r.host_key_generation,
    r.fence_generation,
  ].join(" ")

/** Every place whose key this account holds. */
async function places(): Promise<EnvScope[]> {
  const [{ scopes }, { grants }] = await Promise.all([
    api<Data<"/v1/environment/scopes">>("environment/scopes?workspace=personal"),
    api<Data<"/v1/environment/grants">>("environment/grants?workspace=personal"),
  ])
  const teams = new Set(grants.filter((grant) => grant.acknowledged).map((grant) => grant.team_id))
  return [
    ...scopes.map((head) => ({
      kind: "personal" as const,
      owner: head.owner_id,
      machine: head.machine_id,
      workspace: head.workspace_id,
    })),
    ...[...teams].map((team) => ({ kind: "team" as const, owner: team, machine: "", workspace: team })),
  ]
}

/**
 * Without the machines that wait for the team's approval. Only its owner and admins see everyone's requests, so from
 * anyone else other people's own machines are left out too. The engine refuses who may not read, so they are not tried.
 */
async function admitted(pending: Recipient[], workspace: string, team?: Team): Promise<Recipient[]> {
  const [me, { machine_requests, my_role }] = await Promise.all([
    api<Me>("me"),
    api<Schemas["TeamTeam"]>(`teams/${encodeURIComponent(workspace)}`),
  ])
  const waiting = new Set(machine_requests?.filter((r) => r.state === "pending").map((r) => r.machine_id))
  const seesAll = my_role === "owner" || my_role === "admin"
  const mayRead = (account: string) =>
    !team ||
    team.members.some((m) => m.account_id === account && m.active && ["read", "write"].includes(m.env_permission))
  return pending.filter(
    (r) =>
      !waiting.has(r.machine_id) &&
      (r.team_owned || ((seesAll || r.recipient_account === me.id) && mayRead(r.recipient_account))),
  )
}

async function deliverPlace(scope: EnvScope, given: Set<string>) {
  let pending = (await recipients(scope)).filter((r) => !tried.has(attempt(scope, r)))
  if (pending.length === 0) return
  const team = scope.kind === "team" ? await readTeam(scope) : undefined
  if (scope.workspace !== "personal") pending = await admitted(pending, scope.workspace, team)
  const anchor = pending.length > 0 && (await readScope(scope))
  if (!anchor) return
  const vault = await currentVault()
  const failed = new Map<string, Error>()
  for (const recipient of pending) {
    if (!vaultUnlocked()) return
    try {
      await sendKey(vault, anchor, recipient, team)
      given.add(recipient.machine_id)
    } catch (error) {
      if (!vaultUnlocked()) return
      failed.set(recipient.machine_id, error as Error)
    }
    tried.add(attempt(scope, recipient))
  }
  if (failed.size === 0) return
  // Another tab, or pb, may have been first: only who still lacks the key failed.
  const lacking = await recipients(scope).catch(() => pending)
  for (const { machine_id } of lacking) {
    const error = failed.get(machine_id)
    if (error) setFailure(machine_id, error)
  }
}

/** `error`: the round could not finish, for instance without a network. */
type Round = { given: string[]; error?: Error }

async function deliverAll(): Promise<Round> {
  const given = new Set<string>()
  let failed: Error | undefined
  try {
    for (const scope of vaultUnlocked() ? await places() : []) {
      await deliverPlace(scope, given).catch((error: unknown) => {
        // A place that is not this account's any more.
        if (!(error instanceof ApiError && [403, 404].includes(error.status))) throw error
      })
    }
  } catch (error) {
    failed = error as Error
  }
  return { given: [...given].filter((machine) => !failures.has(machine)), error: failed }
}

/** Gives every machine the keys it may have and lacks, one round at a time. */
export function deliverMissing(): Promise<Round> {
  const round = running.then(deliverAll)
  running = round
  return round
}

/** Tries one machine again; what still fails is its new reason. */
export async function retryDelivery(machine: string): Promise<void> {
  const before = failures.get(machine)
  for (const key of tried) if (key.split(" ")[3] === machine) tried.delete(key)
  const { error } = await deliverMissing()
  if (error) setFailure(machine, error)
  else if (failures.get(machine) === before) setFailure(machine)
}
