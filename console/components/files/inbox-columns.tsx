"use client"

import { CaretRightIcon, DownloadSimpleIcon, FileIcon, FolderIcon } from "@phosphor-icons/react"
import { cn } from "cn"
import { Button } from "@/components/button"
import type { Column } from "@/components/data-table"
import type { FileRow, NoteRow, Row } from "@/components/files/folder-rows"
import { inboxFrom } from "@/lib/files"
import { Time } from "@/components/time"
import { Checkbox } from "@/components/ui/checkbox"
import { Skeleton } from "@/components/ui/skeleton"

/** One level of folders: a row's icon stands under the name of the folder it lies in. */
const step = 24
/** The chevron and its gap, before the icon. */
const chevron = 22
/** The icon and its gap, before the name. */
const icon = 24

/** ui/checkbox.tsx draws nothing of its own for "some of it": the dash is put on here. */
const dash =
  "data-indeterminate:border-primary data-indeterminate:bg-primary data-indeterminate:*:hidden data-indeterminate:before:h-0.5 data-indeterminate:before:w-2 data-indeterminate:before:rounded-full data-indeterminate:before:bg-primary-foreground data-indeterminate:before:content-[''] dark:data-indeterminate:bg-primary"

type Options = {
  /** Whether the list shows a folder, so every row keeps room for the chevron. */
  folders: boolean
  head: { checked: boolean; disabled: boolean; onChange: (on: boolean) => void }
  ticked: (row: FileRow) => boolean
  partly: (row: FileRow) => boolean
  onTick: (row: FileRow, on: boolean) => void
  isOpen: (id: string) => boolean
  setOpen: (id: string, on: boolean) => void
  download: (row: FileRow) => void
}

function Name({ row, options }: { row: FileRow; options: Options }) {
  const { file, above, size } = row
  const open = Boolean(file.folder) && options.isOpen(file.id)
  const Icon = file.folder ? FolderIcon : FileIcon
  const indent = above.length * step
  const from = inboxFrom(file)
  return (
    <>
      <div className="flex min-w-0 items-center gap-2" style={{ paddingLeft: indent }}>
        {options.folders &&
          (file.folder ? (
            <CaretRightIcon
              aria-hidden
              className={cn("size-3.5 shrink-0 text-muted-foreground transition-transform", open && "rotate-90")}
            />
          ) : (
            <span className="w-3.5 shrink-0" />
          ))}
        <Icon className="size-4 shrink-0 text-muted-foreground" />
        {/* Clicking a file downloads it from the machine, end-to-end encrypted; a folder opens in place. */}
        <button
          type="button"
          aria-expanded={file.folder ? open : undefined}
          onClick={() => (file.folder ? options.setOpen(file.id, !open) : options.download(row))}
          onKeyDown={(event) => {
            if (!file.folder || (event.key !== "ArrowRight" && event.key !== "ArrowLeft")) return
            event.preventDefault()
            options.setOpen(file.id, event.key === "ArrowRight")
          }}
          className="truncate-x text-left font-medium outline-none trim-cap after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
          title={`${file.folder ? (open ? "Close" : "Open") : "Download"} ${file.name}`}
        >
          {file.name}
        </button>
        {!file.folder && (
          <DownloadSimpleIcon className="size-3.5 shrink-0 text-muted-foreground opacity-0 transition-opacity group-hover:opacity-100 pointer-coarse:opacity-100" />
        )}
        {from && <span className="min-w-0 truncate text-xs text-muted-foreground max-sm:hidden">{from}</span>}
      </div>
      {/* What the hidden columns say, on a phone. */}
      <div
        className="mt-1 text-xs text-muted-foreground sm:hidden"
        style={{ paddingLeft: indent + (options.folders ? chevron : 0) }}
      >
        {size}
        {size && " · "}
        <Time iso={file.received_at} relative />
        {from && ` · ${from}`}
      </div>
    </>
  )
}

function Note({ row }: { row: NoteRow }) {
  const level = row.above.length * step
  if (row.note === "loading")
    return (
      <>
        <div className="flex h-5 items-center gap-2" style={{ paddingLeft: level + chevron }}>
          <Skeleton className="size-4 shrink-0" />
          <Skeleton className="h-3 w-36 max-w-full" />
        </div>
        <div className="mt-1 flex h-4 items-center sm:hidden" style={{ paddingLeft: level + chevron }}>
          <Skeleton className="h-2.5 w-24" />
        </div>
      </>
    )
  return (
    <div
      className={cn(
        "flex flex-wrap items-center gap-x-3 gap-y-1 whitespace-normal text-muted-foreground",
        row.note === "text" && "text-xs",
      )}
      style={{ paddingLeft: level + chevron + icon }}
      data-sentence
    >
      <span>{row.text}</span>
      {row.retry && (
        <Button variant="outline" className="relative z-10" onClick={() => void row.retry?.()}>
          Retry
        </Button>
      )}
    </div>
  )
}

/** The Inbox list's columns. */
export function inboxColumns(options: Options): Column<Row>[] {
  return [
    {
      header: "Select",
      head: (
        <Checkbox
          aria-label="Select all"
          checked={options.head.checked}
          disabled={options.head.disabled}
          onCheckedChange={options.head.onChange}
        />
      ),
      className: "w-10",
      // Above the row's download button, so ticking a box never starts a download.
      cellClassName: "relative z-10",
      bar: "w-4",
      cell: (row) =>
        !row.note && (
          <Checkbox
            aria-label={`Select ${row.within}${row.file.name}`}
            checked={options.ticked(row)}
            indeterminate={options.partly(row)}
            className={dash}
            onCheckedChange={(on) => options.onTick(row, on)}
          />
        ),
    },
    {
      header: "Name",
      cellClassName: "text-foreground",
      bar: "w-48",
      second: "w-24 sm:hidden",
      cell: (row) => (row.note ? <Note row={row} /> : <Name row={row} options={options} />),
    },
    {
      header: "Size",
      className: "hidden w-[10%] text-right sm:table-cell",
      cellClassName: "whitespace-nowrap tabular-nums",
      bar: "w-12",
      cell: (row) => (row.note ? row.note === "loading" && <Skeleton className="ml-auto h-3 w-12" /> : row.size),
    },
    {
      header: "Received",
      className: "hidden w-[16%] sm:table-cell",
      cellClassName: "whitespace-nowrap",
      bar: "w-24",
      cell: (row) =>
        row.note ? (
          row.note === "loading" && <Skeleton className="h-3 w-24" />
        ) : (
          <span className="relative z-10">
            <Time iso={row.file.received_at} relative />
          </span>
        ),
    },
  ]
}
