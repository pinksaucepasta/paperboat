/** What people read while the server is in maintenance; the same words as shared/maintenance (Go). */
export const underMaintenance = "Paperboat is under maintenance."

/** "We expect to be back around 14:30." in the viewer's zone, with the date when it is another day; undefined without an end ahead. */
export function expectedBack(end: string | null | undefined, now: number, timeZone?: string): string | undefined {
  const at = new Date(end ?? NaN)
  if (!(at.getTime() > now)) return undefined
  const clock = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit", hourCycle: "h23", timeZone })
  const day = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "long", timeZone })
  const year = new Intl.DateTimeFormat("en-GB", { year: "numeric", timeZone })
  const utc = clock.resolvedOptions().timeZone === "UTC" ? " UTC" : ""
  const sameDay = day.format(at) === day.format(now) && year.format(at) === year.format(now)
  return `We expect to be back around ${clock.format(at)}${utc}${sameDay ? "" : ` on ${day.format(at)}`}.`
}
