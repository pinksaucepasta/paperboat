import type { Schemas } from "@/lib/api"

/** YYYY.M.D.build with a real calendar date, as the server takes it. */
export function isVersion(value: string): boolean {
  const m = /^(\d{4})\.(\d{1,2})\.(\d{1,2})\.(\d{1,6})$/.exec(value)
  if (!m || +m[1] < 1) return false
  const [year, month, day] = [+m[1], +m[2], +m[3]]
  return month >= 1 && month <= 12 && day >= 1 && day <= new Date(Date.UTC(year, month, 0)).getUTCDate()
}

export type VersionRow = {
  version: string
  official: boolean
  machines: number
  online: number
  by: Record<string, number>
}

/** The versions in use over all systems, the most used first. */
export function byVersion(rows: Schemas["OperatorFleetVersionRow"][]): VersionRow[] {
  const versions = new Map<string, VersionRow>()
  for (const r of rows) {
    const key = `${r.official}/${r.version}`
    const row = versions.get(key) ?? { version: r.version, official: r.official, machines: 0, online: 0, by: {} }
    row.machines += r.machines
    row.online += r.online
    row.by[r.platform] = (row.by[r.platform] ?? 0) + r.machines
    versions.set(key, row)
  }
  return [...versions.values()].sort(
    (a, b) => b.machines - a.machines || b.version.localeCompare(a.version, "en", { numeric: true }),
  )
}
