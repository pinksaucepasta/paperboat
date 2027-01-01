/** Longer than a machine that is online takes to apply a change and report it. */
export const answersWithin = 2 * 60_000

/** Why Keep awake is not in effect; `waited`: the machine was online for `answersWithin` and reported nothing. */
export function keepAwakeNote(status: string, alias: string, waited: boolean): string | undefined {
  if (status === "unsupported") return "Not supported on this machine"
  if (status === "error") return "Couldn’t apply"
  if (status !== "pending") return undefined
  return waited ? "Its service doesn’t answer. Run pb doctor on it" : `Waiting for ${alias}`
}
