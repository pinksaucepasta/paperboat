"use client"

import { toast } from "sonner"
import { ErrorMessage } from "@/components/error-reference"
import type { InboxFile } from "@/lib/files"
import { formatBytes } from "@/lib/format"
import { inboxDownload } from "@/lib/inbox-download"

/** Downloads under way, by machine and file: one file isn't fetched twice, and leaving the page warns first. */
const active = new Set<string>()
const warn = (event: BeforeUnloadEvent) => event.preventDefault()

/** Small files are saved before a notice would be readable. */
const noticeAfterMs = 500
/** How long the browser may take to copy a saved file out of its private storage. */
const keepMs = 15 * 60_000

function save(blob: Blob, name: string) {
  const url = URL.createObjectURL(blob)
  const link = document.createElement("a")
  link.href = url
  link.download = name
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), keepMs)
}

/**
 * Downloads an Inbox file, the file at `path` inside a folder there, or a whole folder (as a tar) from its machine over the
 * encrypted channel, then hands it to the browser to save. A notice shows how far it is, wherever in the console the person
 * goes meanwhile; a failed download continues with Try again.
 */
export function downloadInboxFile(machine: { id: string }, workspace: string, file: InboxFile, path?: string) {
  const key = `${machine.id}/${file.id}${path ? `/${path}` : ""}`
  if (active.has(key)) return
  let shown = false
  // A folder's size is known with its first bytes.
  let total = file.folder && !path ? Infinity : file.size
  const notice = (received: number) => {
    toast.loading(`Downloading ${file.name}`, {
      id: key,
      description: Number.isFinite(total) ? `${formatBytes(received)} of ${formatBytes(total)}` : undefined,
      duration: Infinity,
      action: { label: "Cancel", onClick: () => download.cancel() },
    })
    shown = true
  }
  let received = 0
  const download = inboxDownload({ machineId: machine.id, workspace, file, path }, (bytes, size) => {
    received = bytes
    total = size
    if (shown) notice(bytes)
  })
  const run = async () => {
    if (active.size === 0) window.addEventListener("beforeunload", warn)
    active.add(key)
    const timer = setTimeout(() => notice(received), noticeAfterMs)
    try {
      const { blob, name } = await download.run()
      save(blob, name)
      toast.dismiss(key)
      setTimeout(download.discard, keepMs)
    } catch (error) {
      if (error instanceof DOMException && error.name === "AbortError") toast.dismiss(key)
      else
        toast.error(`Couldn’t download ${file.name}`, {
          id: key,
          description: <ErrorMessage error={error} />,
          duration: Infinity,
          action: { label: "Try again", onClick: () => void run() },
          onDismiss: download.discard,
        })
    } finally {
      clearTimeout(timer)
      shown = false
      active.delete(key)
      if (active.size === 0) window.removeEventListener("beforeunload", warn)
    }
  }
  void run()
}
