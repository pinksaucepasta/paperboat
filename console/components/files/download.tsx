"use client"

import { toast } from "sonner"
import { ErrorMessage } from "@/components/error-reference"
import type { InboxFile } from "@/lib/files"
import { formatBytes } from "@/lib/format"
import { inboxDownload } from "@/lib/inbox-download"
import { keepPage } from "@/lib/keep-page"

/** Downloads under way, by machine and file: one file isn't fetched twice. */
const active = new Set<string>()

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
 * Downloads an Inbox file, or a whole folder (as a zip), at any depth, from its machine over the
 * encrypted channel, then hands it to the browser to save. A notice shows how far it is, wherever in the console the person
 * goes meanwhile; a failed download continues with Try again.
 */
export function downloadInboxFile(machine: { id: string }, workspace: string, file: InboxFile) {
  const key = `${machine.id}/${file.id}`
  if (active.has(key)) return
  let shown = false
  // A folder's size is known with its first bytes.
  let total = file.folder ? Infinity : file.size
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
  const download = inboxDownload({ machineId: machine.id, workspace, file }, (bytes, size) => {
    received = bytes
    total = size
    if (shown) notice(bytes)
  })
  const run = async () => {
    const letGo = keepPage()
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
      letGo()
    }
  }
  void run()
}
