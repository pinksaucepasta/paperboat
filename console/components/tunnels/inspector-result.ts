import type { Capture } from "@/lib/inspector/feed"

/** The time between two moments, as short as a list needs it. */
export const span = (from: string, to: string) => {
  const ms = Date.parse(to) - Date.parse(from)
  if (!Number.isFinite(ms) || ms < 0) return "—"
  if (ms < 1000) return `${ms} ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)} s`
  const seconds = Math.round(ms / 1000)
  return `${Math.floor(seconds / 60)}m ${seconds % 60}s`
}

export const durationMs = (record: Capture) => Date.parse(record.finished_at) - Date.parse(record.started_at)

/** Why the service gave no answer (tunnelmanager.originHealthCode), in words. */
const failures: Record<string, string> = {
  origin_refused: "Nothing answers on the service’s address. Start it, then replay this request.",
  origin_timeout: "The service didn’t accept the connection in time.",
  origin_tls: "The service’s certificate wasn’t accepted.",
  origin_certificate_changed: "The service’s certificate changed.",
  origin_blocked: "Tunnels never open this address.",
  origin_unreachable: "The service can’t be reached.",
}

/** What came back: the service's status, the 502 the visitor got when it didn't answer, or a private connection. */
export function resultOf(record: Capture): { label: string; tone: string; why?: string } {
  const status = record.response_status
  if (status)
    return {
      label: String(status),
      tone:
        status >= 500
          ? "text-destructive"
          : status >= 400
            ? "text-warning"
            : status >= 200 && status < 300
              ? "text-success"
              : "text-muted-foreground",
    }
  if (record.error_code === "opaque_native_connection")
    return {
      label: "Private",
      tone: "text-muted-foreground",
      why: "A private connection is end-to-end encrypted, so only that it happened is recorded.",
    }
  return { label: "502", tone: "text-destructive", why: failures[record.error_code] ?? "The service didn’t answer." }
}
