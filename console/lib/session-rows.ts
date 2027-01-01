import type { SignInSession } from "@/lib/accounts"
import type { CliSession } from "@/lib/cli-sessions"
import { formatPlatform } from "@/lib/format"

/** One row of "Where you're signed in", shared by own-accounts servers and the cloud. */
export type SessionRow = {
  key: string
  label: string
  href?: string
  /** What sits before the time in the small line (IP address, or "Machine · Linux"). */
  detail?: string
  /** When the newest sign-in in the group was used (or created). */
  lastUsed: string
  timeVerb: "used" | "since"
  current?: boolean
  count: number
  /** Underlying session IDs (cloud CLI sessions) or the representative ID (server-grouped account sessions). */
  ids: string[]
}

const cliKinds = { desktop: "Computer", server: "Server", container: "Container", app: "Paperboat app" }

/** Groups CLI/app sessions that look the same (label, kind, platform, machine) into one row with the newest use. */
export function groupCliSessions(sessions: CliSession[]): SessionRow[] {
  const groups = new Map<string, SessionRow>()
  for (const session of sessions) {
    const kind = session.machine_id ? "Machine" : cliKinds[session.device_type]
    const detail = `${kind} · ${formatPlatform(session.os)}`
    const key = [session.client_label, detail, session.machine_id ?? ""].join("\n")
    const lastUsed = session.last_used_at ?? session.created_at
    const group = groups.get(key)
    if (group) {
      group.ids.push(session.cli_client_session_id)
      group.count += 1
      if (Date.parse(lastUsed) > Date.parse(group.lastUsed)) group.lastUsed = lastUsed
    } else {
      groups.set(key, {
        key,
        label: session.client_label,
        ...(session.machine_id && { href: `/machines/${session.machine_id}` }),
        detail,
        lastUsed,
        timeVerb: "used",
        count: 1,
        ids: [session.cli_client_session_id],
      })
    }
  }
  return [...groups.values()] // the server's order: most recently used first
}

/** Maps one server-grouped GET /v1/auth/sessions row into the shared row shape. */
export function signInSessionRow(session: SignInSession): SessionRow {
  return {
    key: session.session_id,
    label: session.client || "Unknown browser",
    ...(session.address && { detail: session.address }),
    lastUsed: session.last_seen_at ?? session.created_at,
    timeVerb: session.last_seen_at ? "used" : "since",
    current: session.current,
    count: Math.max(1, session.count),
    ids: [session.session_id],
  }
}
