/**
 * Terminal output sequences (decimal strings: they can pass 2^53) and how a page places output by them.
 * A reattach replays from the page's last acknowledged sequence; each byte is drawn once, in order.
 */

export function normalizeSequence(value: string): string {
  if (!/^\d{1,20}$/.test(value)) throw new Error("The terminal returned an invalid sequence number.")
  return value.replace(/^0+(?=\d)/, "")
}

export function compareSequence(left: string, right: string): number {
  const a = normalizeSequence(left)
  const b = normalizeSequence(right)
  if (a.length !== b.length) return a.length < b.length ? -1 : 1
  return a === b ? 0 : a < b ? -1 : 1
}

function subtractSequence(left: string, right: string): string {
  const a = normalizeSequence(left)
  const b = normalizeSequence(right)
  if (compareSequence(a, b) < 0) throw new Error("Terminal output sequences moved backwards.")
  let borrow = 0
  let result = ""
  for (let offset = 0; offset < a.length; offset++) {
    const aIndex = a.length - 1 - offset
    const bIndex = b.length - 1 - offset
    let digit = Number(a[aIndex]) - borrow - (bIndex >= 0 ? Number(b[bIndex]) : 0)
    borrow = digit < 0 ? 1 : 0
    if (digit < 0) digit += 10
    result = String(digit) + result
  }
  return result.replace(/^0+(?=\d)/, "")
}

function sequenceOffset(later: string, earlier: string): number {
  const difference = subtractSequence(later, earlier)
  return difference.length > 7 ? Number.MAX_SAFE_INTEGER : Number(difference)
}

/**
 * Whether an `attached` event keeps the page's screen: a new connection (not a resync) whose replay starts
 * at or before what the page shows, so the replayed output fills exactly the missed part. Otherwise (a
 * resync, or a replay that starts past the page because the output left the machine's history: the
 * worker put the gap marker in the screen) the page resets to the host's screen.
 */
export function keepsScreenOnAttach(resync: boolean, shown: string, replayFrom: string | undefined): boolean {
  return !resync && !!replayFrom && compareSequence(normalizeSequence(replayFrom), shown) <= 0
}

export type PlacedOutput = { kind: "seen" } | { kind: "gap" } | { kind: "draw"; data: Uint8Array }

/** Places output [start, next) against the shown sequence: already drawn, past a gap, or the new bytes to draw. */
export function placeOutput(shown: string | null, start: string, next: string, data: Uint8Array): PlacedOutput {
  if (shown === null) return { kind: "draw", data }
  if (compareSequence(next, shown) <= 0) return { kind: "seen" }
  if (compareSequence(start, shown) > 0) return { kind: "gap" }
  return { kind: "draw", data: compareSequence(start, shown) < 0 ? data.subarray(sequenceOffset(shown, start)) : data }
}
