/** A moment of a recording, in seconds, and the screen rows that change then, as HTML. */
export type Frame = [time: number, rows: [row: number, html: string][]]
export type Recording = { rows: number; columns: number; frames: Frame[] }

export const clock = (seconds: number) =>
  `${Math.floor(seconds / 60)}:${String(Math.floor(seconds % 60)).padStart(2, "0")}`

/** Every row of the screen as it stands at `time`. */
export function screenAt(frames: Frame[], rows: number, time: number) {
  const screen = Array<string>(rows).fill("")
  for (const [at, changes] of frames) if (at <= time) for (const [row, html] of changes) screen[row] = html
  return screen
}

/** Where the clock goes when pauses are skipped: to the next change, once two seconds passed without one. */
export function nextMoment(frames: Frame[], next: number, time: number) {
  const last = frames[next - 1]?.[0] ?? 0
  return next < frames.length && time - last >= 2 ? Math.max(time, frames[next][0]) : time
}
