"use client"

import { useSyncExternalStore } from "react"
import { api, type Data } from "@/lib/api"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import {
  currentVault,
  readScope,
  readTeam,
  recipients,
  sendKey,
  type EnvScope,
  type Recipient,
} from "@/lib/envvault/vault"

/*
 * New machines get the keys of the places they may have by themselves while the variables are unlocked here. Who may is
 * the server's list, which leaves out what a team has not approved; the engine refuses anyone who may not read.
 */

const second = 1_000
/** Gathers the changes of one pairing into one round. */
const settle = 5 * second
/** Between two rounds, however many changes the server tells of. */
const gap = 60 * second

/** What the last round could not do. `rounds`: how many ended since the unlock. */
type Outcome = { rounds: number; error?: Error; places: Map<string, Error>; machines: Map<string, Error> }
const none: Outcome = { rounds: 0, places: new Map(), machines: new Map() }

/** Machine and place already tried since the unlock: a failure is not tried again until someone asks. */
const tried = new Set<string>()
let outcome = none
let lastRound = 0
let due: Promise<unknown> | undefined
let running: Promise<unknown> = Promise.resolve()
const listeners = new Set<() => void>()

function setOutcome(next: Outcome) {
  outcome = next
  listeners.forEach((listener) => listener())
}

export function subscribeDelivery(listener: (outcome: Outcome) => void) {
  const hear = () => listener(outcome)
  listeners.add(hear)
  return () => void listeners.delete(hear)
}

export const useDelivery = () =>
  useSyncExternalStore(
    subscribeDelivery,
    () => outcome,
    () => none,
  )

subscribeVaultLock(() => {
  if (vaultUnlocked()) return
  tried.clear()
  lastRound = 0
  setOutcome(none)
})

const placeKey = (scope: EnvScope) => [scope.workspace, scope.kind, scope.machine].join(" ")
const attempt = (scope: EnvScope, r: Recipient) =>
  [placeKey(scope), r.machine_id, r.installation_generation, r.host_key_generation, r.fence_generation].join(" ")

/** Why the last round did not give a machine the key of one of these places, if it said. */
export const deliveryError = ({ error, places, machines }: Outcome, machine: string, missing: EnvScope[]) =>
  machines.get(machine) ?? missing.map((scope) => places.get(placeKey(scope))).find(Boolean) ?? error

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

/** Gives the machines of `pending` the place's key. `failed` hears who did not get it and why. */
async function give(scope: EnvScope, pending: Recipient[], failed: (machine: string, error: Error) => void) {
  const given: string[] = []
  if (pending.length === 0) return given
  const [vault, anchor, team] = await Promise.all([
    currentVault(),
    readScope(scope),
    scope.kind === "team" ? readTeam(scope) : undefined,
  ])
  if (!anchor) return given
  for (const recipient of pending) {
    if (!vaultUnlocked()) break
    try {
      await sendKey(vault, anchor, recipient, team)
      given.push(recipient.machine_id)
    } catch (error) {
      if (!vaultUnlocked()) break
      failed(recipient.machine_id, error as Error)
    }
    tried.add(attempt(scope, recipient))
  }
  return given
}

async function deliverAll(): Promise<string[]> {
  if (!vaultUnlocked()) return []
  const given = new Set<string>()
  const next: Outcome = { rounds: outcome.rounds + 1, places: new Map(), machines: new Map(outcome.machines) }
  try {
    for (const scope of await places()) {
      try {
        const pending = (await recipients(scope)).filter((r) => !tried.has(attempt(scope, r)))
        const got = await give(scope, pending, (machine, error) => next.machines.set(machine, error))
        got.forEach((machine) => given.add(machine))
      } catch (error) {
        next.places.set(placeKey(scope), error as Error) // the other places still get theirs
      }
    }
  } catch (error) {
    next.error = error as Error
  }
  if (!vaultUnlocked()) return []
  lastRound = Date.now()
  setOutcome(next)
  return [...given].filter((machine) => !next.machines.has(machine))
}

/** Gives every machine the keys it may have and lacks, one round at a time. Returns the machines that now have them. */
export function deliverMissing(): Promise<string[]> {
  const round = running.then(deliverAll)
  running = round
  return round
}

/**
 * A round soon: at once after an unlock, else when the gap since the last one is over. Changes until then are in that
 * same round, so all but the first caller hear nothing.
 */
export async function deliverSoon(ready: () => Promise<void>): Promise<string[]> {
  if (due) return []
  const wait = lastRound ? Math.max(settle, lastRound + gap - Date.now()) : 0
  due = new Promise((resolve) => setTimeout(resolve, wait)).then(ready)
  await due.finally(() => (due = undefined))
  return deliverMissing()
}

/** Someone asked: gives one machine the keys of these places. Throws the first reason it did not get one. */
export async function sendTo(machine: string, missing: EnvScope[]): Promise<void> {
  let failure: Error | undefined
  for (const scope of missing) {
    const pending = (await recipients(scope)).filter((recipient) => recipient.machine_id === machine)
    await give(scope, pending, (_, error) => (failure ??= error))
  }
  if (failure) throw failure
  const machines = new Map(outcome.machines)
  machines.delete(machine)
  setOutcome({ ...outcome, machines })
}
