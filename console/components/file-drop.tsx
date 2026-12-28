"use client"

import { FileIcon, FolderIcon, UploadSimpleIcon, XIcon } from "@phosphor-icons/react"
import { useEffect, useRef, useState } from "react"
import { errorToast } from "@/components/error-reference"
import { ChooseFolder } from "@/components/files/choose-folder"
import { Button } from "@/components/button"
import { countItems, droppedFiles, isFolder, pickedFolder } from "@/lib/folder-upload"
import { formatBytes } from "@/lib/format"
import { cn } from "@/lib/utils"
import { useShellState } from "@/lib/use-shell-state"

/**
 * Files and folders dropped anywhere on the page (Tunnels shares one, Files sends them to an Inbox). Returns
 * the dropped files (for the dialog) and whether files are being dragged over (for the overlay).
 * A dialog's own drop zone (`data-file-drop`) keeps its drops to itself.
 */
export function usePageFileDrop() {
  const [files, setFiles] = useShellState<File[]>("file-drop.tsx:files", [])
  const [over, setOver] = useState(false)
  const depth = useRef(0)
  useEffect(() => {
    const hasFiles = (event: DragEvent) => event.dataTransfer?.types.includes("Files") ?? false
    const enter = (event: DragEvent) => {
      if (!hasFiles(event)) return
      depth.current++
      setOver(true)
    }
    const leave = (event: DragEvent) => {
      if (!hasFiles(event)) return
      depth.current = Math.max(0, depth.current - 1)
      if (depth.current === 0) setOver(false)
    }
    const overPage = (event: DragEvent) => {
      if (!hasFiles(event)) return
      event.preventDefault()
      if (event.dataTransfer) event.dataTransfer.dropEffect = "copy"
    }
    const drop = (event: DragEvent) => {
      if (!hasFiles(event)) return
      event.preventDefault()
      depth.current = 0
      setOver(false)
      if ((event.target as Element | null)?.closest?.("[data-file-drop]")) return
      droppedFiles(event.dataTransfer).then(
        (dropped) => dropped.length && setFiles(dropped),
        (error: Error) => errorToast("Couldn’t take the folder", error),
      )
    }
    window.addEventListener("dragenter", enter)
    window.addEventListener("dragleave", leave)
    window.addEventListener("dragover", overPage)
    window.addEventListener("drop", drop)
    return () => {
      window.removeEventListener("dragenter", enter)
      window.removeEventListener("dragleave", leave)
      window.removeEventListener("dragover", overPage)
      window.removeEventListener("drop", drop)
    }
  }, [setFiles])
  return { files, over, clear: () => setFiles([]) }
}

/** The page-wide hint while files are dragged over the page. */
export function DropOverlay({ title, detail }: { title: string; detail: string }) {
  return (
    <div className="pointer-events-none fixed inset-0 z-40 flex items-center justify-center bg-background/70 backdrop-blur-sm">
      <div className="flex flex-col items-center gap-2 rounded-xl border border-dashed border-ring bg-surface px-10 py-8 text-sm">
        <UploadSimpleIcon className="size-6 text-muted-foreground" />
        <span className="font-medium">{title}</span>
        <span className="text-xs text-muted-foreground">{detail}</span>
      </div>
    </div>
  )
}

/**
 * Where a dialog takes files and folders: drop them, or click to choose. That is the only step, except for a chosen folder: the
 * browser picks one at a time, so it waits here for others until the button below is pressed.
 */
export function FileDropZone({
  action,
  disabled,
  title,
  hint,
  onFiles,
}: {
  action: "send" | "share" | "upload"
  disabled?: boolean
  /** Replaces the words of the zone (files already wait for a destination). */
  title?: string
  hint?: string
  onFiles: (files: File[]) => void
}) {
  const input = useRef<HTMLInputElement>(null)
  const [over, setOver] = useState(false)
  const [reading, setReading] = useState(false)
  const [chosen, setChosen] = useState<File[]>([])
  const [picked, setPicked] = useState<File[]>([])
  const closed = useRef(false)
  useEffect(() => {
    closed.current = false
    return () => {
      closed.current = true
    }
  }, [])
  const take = async (files: File[] | Promise<File[]>, folder = false) => {
    setReading(true)
    try {
      const taken = await files
      if (closed.current || !taken.length) return
      if (folder) setPicked((before) => [...before, ...taken])
      if (folder || chosen.length) setChosen((before) => [...before, ...taken])
      else onFiles(taken)
    } catch (error) {
      errorToast("Couldn’t take the folder", error)
    } finally {
      setReading(false)
    }
  }
  return (
    <>
      <button
        type="button"
        data-file-drop
        disabled={disabled || reading}
        onClick={() => input.current?.click()}
        onDragOver={(event) => {
          event.preventDefault()
          event.dataTransfer.dropEffect = "copy"
          setOver(true)
        }}
        onDragLeave={() => setOver(false)}
        onDrop={(event) => {
          event.preventDefault()
          setOver(false)
          void take(droppedFiles(event.dataTransfer))
        }}
        className={cn(
          "flex flex-col items-center justify-center gap-2 rounded-lg border border-dashed border-input bg-surface text-sm transition-colors outline-none hover:border-ring/60 focus-visible:ring-2 focus-visible:ring-ring/30 disabled:pointer-events-none disabled:opacity-50",
          chosen.length ? "h-28" : "h-44",
          over && "border-ring bg-ring/5",
        )}
      >
        <UploadSimpleIcon className="size-5 text-muted-foreground" />
        <span className="font-medium">
          {reading
            ? "Reading the folder…"
            : (title ?? (over ? `Drop to ${chosen.length ? "add" : action}` : "Drop files or folders here"))}
        </span>
        <span className="text-xs text-muted-foreground">{hint ?? "or click to choose files"}</span>
      </button>
      {chosen.length > 0 && (
        <ul className="flex max-h-40 flex-col gap-1 overflow-y-auto">
          {chosen.map((file, index) => {
            const Icon = isFolder(file) ? FolderIcon : FileIcon
            return (
              <li key={index} className="flex min-w-0 items-center gap-3 rounded-lg bg-surface py-1 pr-1 pl-3 text-sm">
                <Icon className="size-4 shrink-0 text-muted-foreground" />
                <span className="min-w-0 flex-1 truncate">{file.name}</span>
                <span className="shrink-0 text-xs text-muted-foreground tabular-nums">{formatBytes(file.size)}</span>
                <Button
                  variant="ghost"
                  size="icon-lg"
                  aria-label={`Remove ${file.name}`}
                  onClick={() => setChosen(chosen.filter((other) => other !== file))}
                >
                  <XIcon />
                </Button>
              </li>
            )
          })}
        </ul>
      )}
      {/* The browser names a chosen folder's files only, so nobody can tell whether it had empty ones. */}
      {chosen.some((file) => picked.includes(file)) && (
        <p className="truncate text-xs text-muted-foreground">
          Empty folders are left out. Drop the folder to keep them.
        </p>
      )}
      {!title && (
        <div className="flex items-center justify-between gap-2">
          <ChooseFolder
            disabled={disabled || reading}
            another={chosen.length > 0}
            onChoose={(files) => void take(pickedFolder(files), true)}
          />
          {chosen.length > 0 && (
            <Button size="lg" disabled={disabled || reading} onClick={() => onFiles(chosen)}>
              {{ send: "Send", share: "Share", upload: "Upload" }[action]} {countItems(chosen)}
            </Button>
          )}
        </div>
      )}
      <input
        ref={input}
        type="file"
        multiple
        hidden
        onChange={(event) => {
          const files = Array.from(event.currentTarget.files ?? [])
          event.currentTarget.value = ""
          void take(files)
        }}
      />
    </>
  )
}
