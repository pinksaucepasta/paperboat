import { useState } from "react"

/** Whether a setting's dialog is open. It opens on what holds now: another admin may have changed it since the page was read. */
export function useEditing(query: { refetch: () => Promise<unknown> }) {
  const [editing, setEditing] = useState(false)
  return [
    editing,
    (open: boolean) => (open ? void query.refetch().then(() => setEditing(true)) : setEditing(false)),
  ] as const
}
