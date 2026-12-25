import { updating } from "@/lib/presence"

type Update = { state: string; current_version?: string; target_version?: string; error_code?: string }

/** What the machine list says beside a version. `action` names the button that starts the update. */
export type UpdateView =
  | { kind: "busy"; label: string }
  | { kind: "problem"; label: string }
  | { kind: "offer"; label: string; action: "Update" | "Update now" }

const held = new Map([
  ["waiting_ssh", "Waiting for an open SSH session"],
  ["waiting_tunnel", "Waiting for an open tunnel"],
  ["waiting_transfer", "Waiting for a file transfer"],
])

export function updateView(update: Update | null | undefined): UpdateView | null {
  if (!update) return null
  const { state, error_code: code, target_version: target, current_version: current } = update
  if (state === "deferred" && code === "version_unknown")
    return { kind: "problem", label: "This server names a version of pb that does not exist. Tell your admin." }
  if (!target) return null
  if (updating.has(state)) return { kind: "busy", label: `Updating to ${target}` }
  if (state === "rolled_back") return { kind: "problem", label: `Update to ${target} failed, back on ${current}` }
  if (state === "failed") return { kind: "problem", label: `Update to ${target} failed` }
  if (state !== "deferred") return null
  if (code === "version_withdrawn")
    return { kind: "problem", label: `${target} was withdrawn. Your admin must update the server.` }
  const waiting = held.get(code ?? "")
  if (waiting) return { kind: "offer", label: waiting, action: "Update now" }
  const label =
    code === "automatic_off" ? "Update available" : code === "below_minimum" ? "Update needed" : "Update waiting"
  return { kind: "offer", label, action: "Update" }
}
