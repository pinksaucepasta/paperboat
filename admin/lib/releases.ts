import type { Schemas } from "@/lib/api"

/** A signing request or a signed decision; the API document types both lists as plain objects (releaseauthority.Request, Record). */
export type Decision = { id: string; release_id: string; action: "promote" | "pause" | "quarantine" | "revoke"; version: string; platform: string; architecture: string; policy_revision: number; rollout_percentage: number }
export type Request = Decision & { status: string; created_at: string }
export type SignedDecision = Decision & { imported_at: string }

/** YYYY.M.D.build with a real calendar date, as the server takes it. */
export function isVersion(value: string): boolean {
  const m = /^(\d{4})\.(\d{1,2})\.(\d{1,2})\.(\d{1,6})$/.exec(value)
  if (!m || +m[1] < 1) return false
  const [year, month, day] = [+m[1], +m[2], +m[3]]
  return month >= 1 && month <= 12 && day >= 1 && day <= new Date(Date.UTC(year, month, 0)).getUTCDate()
}

type Target = Pick<Decision, "version" | "platform" | "architecture">
const targetOf = (d: Target) => `${d.version}/${d.platform}/${d.architecture}`

/** The decision that counts for each version and system: the one with the highest number. */
export function latestDecisions(signed: SignedDecision[]): SignedDecision[] {
  const latest = new Map<string, SignedDecision>()
  for (const d of signed) if (d.policy_revision > (latest.get(targetOf(d))?.policy_revision ?? 0)) latest.set(targetOf(d), d)
  return [...latest.values()]
}

/** The number a new decision needs: decisions about one version and system count up. */
export const aheadOf = (d: Target, signed: SignedDecision[]) => Math.max(0, ...signed.filter((s) => targetOf(s) === targetOf(d)).map((s) => s.policy_revision)) + 1

/** A pasted signed file, or nothing when it is not one. */
export function releaseFile(text: string): { release_id: string } | undefined {
  if (!text.trim() || text.length > 64 << 10) return
  try {
    const value: unknown = JSON.parse(text)
    if (value && typeof value === "object" && "release_id" in value && typeof value.release_id === "string") return value as { release_id: string }
  } catch {}
}

export type VersionRow = { version: string; official: boolean; machines: number; online: number; by: Record<string, number> }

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
  return [...versions.values()].sort((a, b) => b.machines - a.machines || b.version.localeCompare(a.version, "en", { numeric: true }))
}
