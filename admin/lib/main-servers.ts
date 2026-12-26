import type { components } from "@/lib/api-schema"

type Machine = components["schemas"]["MainServer"]

export const partNames: Record<Machine["parts"][number], string> = {
  server: "Server",
  console: "Console",
  admin: "Admin panel",
  database: "Database",
  storage: "File storage",
  node: "Tunnels and relay",
  watcher: "Watcher",
}

/** The share of the fullest disk, which is the one that stops the machine. */
export function fullestDisk(disks: Machine["disks"]) {
  const shares = disks.filter((disk) => disk.bytes > 0).map((disk) => disk.used_bytes / disk.bytes)
  return shares.length > 0 ? `${Math.round(Math.max(...shares) * 100)}%` : "Unknown"
}

/** "Server, console, admin panel": a capital to start with, the rest as in a sentence. */
export const runs = (parts: Machine["parts"]) =>
  parts.map((part, index) => (index ? partNames[part].toLowerCase() : partNames[part])).join(", ")
