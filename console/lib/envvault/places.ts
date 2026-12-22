"use client"

import { acceptTeamKeys, newTeamKeys } from "@/lib/envvault/manage"
import {
  DeliveryPending,
  listVariables,
  removeVariables,
  saveVariables,
  type EnvRecord,
  type EnvScope,
  type Source,
  type Variable,
} from "@/lib/envvault/vault"
import { namedVaultNames, vaultSource } from "@/lib/recipe-vaults"

/*
 * The places a variable can be set for, as the pages use them: the team, all your machines, one machine, or a
 * recipe vault. The closest one wins on a machine: that machine, then all your machines, then the team. Recipe
 * vaults are apart: only the machines a recipe sets up read them.
 */

export type VaultPlace = { vault: string; workspace: string }
export type Place = EnvScope | VaultPlace
export const inVault = (place: Place): place is VaultPlace => "vault" in place

export const precedence =
  "The closest value wins: one machine, then all your machines, then the team."

/** 0 is closest. */
const distance = (scope: EnvScope) => (scope.machine ? 0 : scope.kind === "personal" ? 1 : 2)

export const samePlace = (a: Place, b: Place) =>
  inVault(a) || inVault(b)
    ? inVault(a) && inVault(b) && a.vault === b.vault
    : a.kind === b.kind && a.machine === b.machine && a.workspace === b.workspace

/** By name, and for one name the closest place first. */
export const byName = (a: Variable, b: Variable) =>
  a.name.localeCompare(b.name) ||
  distance(a.scope) - distance(b.scope) ||
  a.scope.machine.localeCompare(b.scope.machine)

/** What one machine gets: each name once, with the value it uses and the ones that value replaces there. */
export function usedOn(machine: string, variables: Variable[]): { variable: Variable; replaces: Variable[] }[] {
  const used = new Map<string, { variable: Variable; replaces: Variable[] }>()
  for (const variable of [...variables].sort(byName)) {
    if (variable.scope.machine && variable.scope.machine !== machine) continue
    const closer = used.get(variable.name)
    if (closer) closer.replaces.push(variable)
    else used.set(variable.name, { variable, replaces: [] })
  }
  return [...used.values()]
}

export type VariableList = Awaited<ReturnType<typeof listVariables>> & { keyError?: Error }

/** The workspace's variables. In a team, a key someone gave the user since is taken in first, so its names show. */
export async function loadVariables(workspace: string, team: boolean, signal?: AbortSignal): Promise<VariableList> {
  const [list, keys] = await Promise.all([listVariables(workspace, signal), team ? newTeamKeys(signal) : []])
  if (keys.length === 0) return list
  try {
    await acceptTeamKeys(keys)
  } catch (error) {
    return { ...list, keyError: error as Error } // the user's own variables still show
  }
  return listVariables(workspace, signal)
}

export const savePlace = (place: Place, source: Source, windows: boolean): Promise<unknown> =>
  inVault(place) ? namedVaultNames(place.workspace, place.vault, source) : saveVariables(place, source, windows)

export const removeFrom = (place: Place, name: string): Promise<unknown> =>
  inVault(place)
    ? namedVaultNames(place.workspace, place.vault, { remove: [name] })
    : removeVariables(place, [name])

/** Copies a variable's value to another place without showing it: it is opened and sealed again in the worker. */
export async function copyTo(
  from: { place: Place; name: string; record?: EnvRecord },
  to: Place,
  { move, windows }: { move: boolean; windows: boolean },
): Promise<void> {
  const source: Source = inVault(from.place)
    ? { copy_vault: await vaultSource(from.place.workspace, from.place.vault, [from.name]) }
    : { copy: [from.record!] }
  let pending: DeliveryPending | undefined
  const saved = (error: unknown) => {
    if (!(error instanceof DeliveryPending)) throw error
    pending = error // saved, so a move goes on; the machines that still wait are named at the end
  }
  await savePlace(to, source, windows).catch(saved)
  if (move) await removeFrom(from.place, from.name).catch(saved)
  if (pending) throw pending
}
