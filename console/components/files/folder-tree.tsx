"use client"

import { FileTree, useFileTree, type UseFileTreeResult } from "@pierre/trees/react"
import { useEffect, useState } from "react"
import { listInboxFolder, type InboxFile, type InboxListing } from "@/lib/files"
import { formatBytes } from "@/lib/format"
import { downloadInboxFile } from "@/components/files/download"

/** The console's colours, type and control height on the tree, which draws in a shadow root of its own. */
const look = {
  "--trees-bg-override": "transparent",
  "--trees-bg-muted-override": "var(--surface)",
  "--trees-fg-override": "var(--foreground)",
  "--trees-fg-muted-override": "var(--muted-foreground)",
  "--trees-accent-override": "var(--ring)",
  "--trees-selected-bg-override": "var(--surface)",
  "--trees-selected-fg-override": "var(--foreground)",
  "--trees-focus-ring-color-override": "var(--ring)",
  "--trees-border-color-override": "var(--divider)",
  "--trees-border-radius-override": "var(--radius-md)",
  "--trees-font-family-override": "var(--font-sans)",
  "--trees-font-size-override": "var(--text-sm)",
  "--trees-file-icon-color": "var(--muted-foreground)",
} as React.CSSProperties
const rowHeight = 40

/**
 * What a folder in an Inbox holds (@pierre/trees). A folder's content is asked of the machine when it is opened, one level
 * at a time; choosing a file downloads it.
 */
export default function FolderTree({
  machine,
  workspace,
  folder,
  top,
}: {
  machine: { id: string }
  workspace: string
  folder: InboxFile
  top: InboxListing
}) {
  /** Folders with more in them than the machine lists. */
  const [cut, setCut] = useState<string[]>(top.total > top.items.length ? [folder.name] : [])
  const [sizes] = useState(() => new Map<string, number>())
  /** A listing in the tree's words: full paths, a folder's ending in "/". */
  const [page] = useState(() => (above: string, { items }: InboxListing) => {
    for (const item of items) if (!item.folder) sizes.set(above + item.name, item.size)
    const folders = items.filter((item) => item.folder).map((item) => `${above}${item.name}/`)
    return {
      paths: [...folders, ...items.filter((item) => !item.folder).map((item) => above + item.name)],
      unloadedDirectories: folders,
    }
  })
  const [start] = useState(() => page("", top))
  const { model }: UseFileTreeResult = useFileTree({
    ...start,
    initialExpansion: "closed",
    flattenEmptyDirectories: false,
    itemHeight: rowHeight,
    icons: { set: "minimal", colored: false },
    labels: { folderLoading: "Loading…", folderLoadError: "Couldn’t open. Close the folder and open it again." },
    renderRowDecoration: ({ item }) => {
      const size = sizes.get(item.path)
      return size === undefined ? null : { text: formatBytes(size) }
    },
    onSelectionChange: ([path, ...more]) => {
      const size = path === undefined || more.length ? undefined : sizes.get(path)
      if (path === undefined || size === undefined) return
      downloadInboxFile(machine, workspace, { ...folder, name: path.split("/").at(-1)!, size }, path)
      // Not selected any more, so choosing it again downloads it again.
      queueMicrotask(() => model.getItem(path)?.deselect())
    },
  })
  useEffect(() => {
    const loads = model.loadOnExpand(async (directory) => {
      const listing = await listInboxFolder(machine.id, workspace, folder.id, directory.replace(/\/$/, ""))
      if (listing.total > listing.items.length) setCut((current) => [...new Set([...current, directory])])
      return page(directory, listing)
    })
    return () => loads.dispose()
  }, [model, machine.id, workspace, folder.id, page])
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <FileTree model={model} aria-label={folder.name} style={{ ...look, height: "min(28rem, 55svh)" }} />
      <p className="text-xs text-muted-foreground">
        {cut.length
          ? `Only the first 1,000 of ${cut.map((name) => name.replace(/\/$/, "")).join(", ")} are shown. The folder’s download has all of them.`
          : "Choose a file to download it. Hidden files and links aren’t listed."}
      </p>
    </div>
  )
}
