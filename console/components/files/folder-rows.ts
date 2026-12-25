"use client"

import { useQueries } from "@tanstack/react-query"
import { ApiError } from "@/lib/api"
import { inboxFolderQuery, inboxSize, type InboxFile, type InboxListing } from "@/lib/files"
import { useShellState } from "@/lib/use-shell-state"

export type Owner = { id: string; alias: string }

/** A file or folder: `above`, the ids of the folders it lies in; `within`, their names as a path. */
export type FileRow = {
  note?: undefined
  file: InboxFile
  machine: Owner
  above: string[]
  within: string
  size: string
}
/** What an open folder says instead of, or after, its content. */
export type NoteRow = {
  note: "loading" | "failed" | "empty" | "text"
  key: string
  above: string[]
  text?: string
  retry?: () => unknown
}
export type Row = FileRow | NoteRow

/** An open folder's listing, as its query has it. */
type Folder = { data?: InboxListing; error: Error | null; refetch: () => unknown }

/** The open folders of one machine's Inbox, each read from the machine and refreshed like the Inbox itself. */
export function useOpenFolders(machineId: string, workspace: string | undefined, top: InboxFile[] | undefined) {
  const [opened, setOpened] = useShellState<Set<string>>(`files/folder-rows.ts:${machineId}`, new Set())
  const ids = [...opened]
  const results = useQueries({
    queries: ids.map((id) => ({
      ...inboxFolderQuery(machineId, workspace ?? "", id),
      enabled: Boolean(workspace),
    })),
  })
  const folder = (id: string): Folder | undefined => (opened.has(id) ? results[ids.indexOf(id)] : undefined)
  const children = (id: string) => folder(id)?.data?.items

  // A folder that is gone from the machine closes by itself. One that is still listed stays open: after Paperboat
  // restarted there, the machine knows a nested id again only once the folder above it was listed.
  const listed = new Set([top ?? [], ...results.map((one) => one.data?.items ?? [])].flat().map((file) => file.id))
  const gone = ids.filter((id, index) => {
    const { error } = results[index]
    return top && error instanceof ApiError && error.code === "inbox_file_not_found" && !listed.has(id)
  })
  if (gone.length) setOpened((current) => new Set([...current].filter((id) => !gone.includes(id))))

  const close = (open: Set<string>, id: string) => {
    if (!open.delete(id)) return
    for (const child of children(id) ?? []) close(open, child.id)
  }
  const setOpen = (id: string, on: boolean) =>
    setOpened((current) => {
      const next = new Set(current)
      if (on) next.add(id)
      else close(next, id)
      return next
    })
  return { folder, children, isOpen: (id: string) => opened.has(id), setOpen }
}

/** A folder below the first level may come without a count; its listing has it once it is open. */
function sizeOf(file: InboxFile, depth: number, folder: Folder | undefined) {
  if (!file.folder || !depth || file.items !== undefined) return inboxSize(file)
  return folder?.data ? inboxSize({ ...file, items: folder.data.total }) : ""
}

/** The list's rows: each entry, and under an open folder what it holds, at any depth. */
export function withFolders(entries: Omit<FileRow, "size">[], open: (id: string) => Folder | undefined): Row[] {
  return entries.flatMap((entry) => {
    const folder = entry.file.folder ? open(entry.file.id) : undefined
    const row = { ...entry, size: sizeOf(entry.file, entry.above.length, folder) }
    return folder ? [row, ...inside(row, folder, open)] : [row]
  })
}

function inside(row: FileRow, folder: Folder, open: (id: string) => Folder | undefined): Row[] {
  const above = [...row.above, row.file.id]
  const note = (kind: NoteRow["note"], rest: Partial<NoteRow> = {}): NoteRow => ({
    note: kind,
    key: `${row.file.id}/${kind}`,
    above,
    ...rest,
  })
  const { data, error, refetch } = folder
  if (!data) {
    if (error) return [note("failed", { text: error.message, retry: refetch })]
    const count = Math.min(8, Math.max(1, row.file.items ?? 1))
    return Array.from({ length: count }, (_, index) => note("loading", { key: `${row.file.id}/loading${index}` }))
  }
  const within = `${row.within}${row.file.name}/`
  const rows = withFolders(
    data.items.map((file) => ({ file, machine: row.machine, above, within })),
    open,
  )
  if (!data.total) rows.push(note("empty", { text: "Empty folder" }))
  if (data.left_out) rows.push(note("text", { text: "Links aren’t listed." }))
  if (data.total > data.items.length)
    rows.push(
      note("text", {
        key: `${row.file.id}/cut`,
        text: "Only the first 1,000 are shown. The folder’s download has all of them.",
      }),
    )
  return rows
}
