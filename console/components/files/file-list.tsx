"use client"

import {
  DownloadSimpleIcon,
  FileIcon,
  FolderIcon,
  FolderOpenIcon,
  LinkIcon,
  PaperPlaneTiltIcon,
  TrashIcon,
} from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useDeferredValue } from "react"
import { toast } from "sonner"
import { ApiError, meQuery, useApiQuery, useMachine, useWorkspace, type Machine } from "@/lib/api"
import {
  decideRequest,
  deleteInboxFile,
  fileKeys,
  inboxNames,
  inboxQuery,
  inboxSize,
  maxSharedFiles,
  requestsQuery,
  type InboxFile,
  type InboxRequest,
} from "@/lib/files"
import { cursorPageSize } from "@/lib/cursor-pages"
import { formatBytes } from "@/lib/format"
import { useLastCount } from "@/lib/last-count"
import { RequestFileName } from "@/components/files/request-files"
import { downloadInboxFile } from "@/components/files/download"
import { FolderDialog } from "@/components/files/folder-dialog"
import { SendFilesButton, SendFilesDialog } from "@/components/files/file-dialogs"
import { DropOverlay, usePageFileDrop } from "@/components/file-drop"
import { ShareDialog, ShareFileButton } from "@/components/files/share-dialog"
import { Transfers } from "@/components/files/transfers"
import { useListScope } from "@/components/list-scope"
import { ConfirmAction, ListToolbar } from "@/components/list-toolbar"
import { ListPager } from "@/components/list-pager"
import { MachineChooser } from "@/components/machine-chooser"
import { useCurrentMachine } from "@/components/machine-shell"
import { RowMenus, type Entry } from "@/components/row-menus"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { LoadError } from "@/components/load-error"
import { SectionHeading } from "@/components/section"
import { errorToast } from "@/components/error-reference"
import { Table } from "@/components/data-table"
import { usePageParam } from "@/lib/use-page-param"
import { useShellState } from "@/lib/use-shell-state"

const filesOf = (id: string) => `/files?machine=${encodeURIComponent(id)}`

/** The machine page's Files tab. */
export function MachineFiles() {
  return <FileList machine={useCurrentMachine()} />
}

type Row = { file: InboxFile; machine: { id: string; alias: string } }
const rowKey = (row: Row) => `${row.machine.id}/${row.file.id}`

/**
 * One machine's Paperboat Inbox: files sent from here, dropped into a terminal, sent with `pb send`,
 * or approved from a teammate. Files are browsed one machine at a time (picked from the list or the
 * header); the machine answers for its own Inbox live, nothing is stored, and an offline machine's
 * Inbox is unavailable until it is back.
 */
export function FileList({ machine: tabMachine }: { machine?: Machine }) {
  const { scope } = useListScope(tabMachine)
  return (
    <section className="flex flex-col gap-4">
      <Requests scope={scope} />
      <Transfers scope={scope} />
      {scope ? <MachineInbox machineId={scope} /> : <ChooseMachine />}
    </section>
  )
}

/** Files with no machine: the list to pick from, and Send files to any of them (files dropped anywhere wait for the choice). */
function ChooseMachine() {
  const drop = usePageFileDrop()
  return (
    <>
      {drop.over && !drop.files.length && <DropOverlay title="Drop to send" detail="Then choose the machines" />}
      {drop.files.length > 0 && <SendFilesDialog choose files={drop.files} onClose={drop.clear} />}
      <MachineChooser
        href={filesOf}
        action={
          <>
            <ShareFileButton />
            <SendFilesButton choose />
          </>
        }
      />
    </>
  )
}

function MachineInbox({ machineId }: { machineId: string }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const target = useMachine(machineId)
  const machine = target.data
  const inbox = useApiQuery({
    ...inboxQuery(machineId, workspace?.id ?? ""),
    enabled: Boolean(workspace && machine?.online),
  })
  const [search, setSearch] = useShellState("files/file-list.tsx:search", "")
  const q = useDeferredValue(search.trim().toLowerCase())
  const pages = usePageParam(`files|${q}|${machineId}`)
  const [selected, setSelected] = useShellState<Set<string>>("files/file-list.tsx:selected", new Set())
  const [together, setTogether] = useShellState<"share" | "send" | "delete" | null>(
    "files/file-list.tsx:together",
    null,
  )
  const [opened, setOpened] = useShellState<string | null>("files/file-list.tsx:opened", null)
  const drop = usePageFileDrop()

  const offline =
    (machine && !machine.online) || (inbox.error instanceof ApiError && inbox.error.code === "machine_offline")
  const loading = !machine || (machine.online && inbox.isPending && !offline)
  const owner = { id: machineId, alias: machine?.alias ?? "" }
  const lastRows = useLastCount(
    `files:${machineId}`,
    inbox.data ? Math.min(inbox.data.items?.length ?? 0, cursorPageSize) : undefined,
  )
  const rows: Row[] = (inbox.data?.items ?? [])
    .filter((file) => !q || file.name.toLowerCase().includes(q))
    .map((file) => ({ file, machine: owner }))
  // Deleting the last page's files leaves the page before it.
  const page = Math.min(pages.page, Math.max(1, Math.ceil(rows.length / cursorPageSize)))
  const from = (page - 1) * cursorPageSize
  const shown = rows.slice(from, from + cursorPageSize)
  const truncated = inbox.data && inbox.data.total > inbox.data.items.length
  const openedRow = opened === null ? undefined : rows.find((row) => row.file.id === opened)
  const selectedRows = rows.filter((row) => selected.has(rowKey(row)))
  const allSelected = shown.length > 0 && shown.every((row) => selected.has(rowKey(row)))
  const toggle = (keys: string[], on: boolean) =>
    setSelected((current) => {
      const next = new Set(current)
      for (const key of keys) next[on ? "add" : "delete"](key)
      return next
    })

  const dropped = (
    <>
      {drop.over && !drop.files.length && <DropOverlay title="Drop to send" detail="They go to a machine’s Inbox" />}
      {drop.files.length > 0 && <SendFilesDialog machine={machine} files={drop.files} onClose={drop.clear} />}
    </>
  )

  // A link to a machine that was removed or isn't shared with you: say so, instead of loading for good.
  if (!machine && !target.isPending)
    return target.isError && !(target.error instanceof ApiError && target.error.status === 404) ? (
      <LoadError what="this machine" error={target.error} retry={() => target.refetch()} />
    ) : (
      <Empty className="py-16" data-inbox-gone>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <FolderIcon />
          </EmptyMedia>
          <EmptyTitle>This machine doesn’t exist or isn’t shared with you</EmptyTitle>
        </EmptyHeader>
        <EmptyContent>
          <Button variant="outline" size="lg" nativeButton={false} render={<Link href="/files" />}>
            All machines
          </Button>
        </EmptyContent>
      </Empty>
    )

  const empty = !loading && rows.length === 0 && !q && !inbox.isError

  if (offline) {
    return (
      <Empty className="py-16" data-inbox-offline>
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <FolderIcon />
          </EmptyMedia>
          <EmptyTitle>{machine?.alias ?? "This machine"} is offline</EmptyTitle>
          <EmptyDescription>
            Its files are kept on the machine, so they show again when it’s back online.
          </EmptyDescription>
        </EmptyHeader>
      </Empty>
    )
  }

  return (
    <>
      {dropped}
      {empty ? (
        <Empty className="py-16">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <FolderIcon />
            </EmptyMedia>
            <EmptyTitle>{machine ? `${machine.alias}’s Inbox is empty` : "The Inbox is empty"}</EmptyTitle>
          </EmptyHeader>
          <EmptyContent className="flex-row justify-center">
            <ShareFileButton machine={machine} />
            <SendFilesButton machine={machine} />
          </EmptyContent>
        </Empty>
      ) : (
        <div className="flex flex-col gap-3">
          <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search files" }}>
            {/* What is selected takes the place of what starts with a new file. */}
            {selectedRows.length > 0 ? (
              <>
                <Button
                  variant="secondary"
                  size="lg"
                  disabled={selectedRows.length > maxSharedFiles}
                  title={selectedRows.length > maxSharedFiles ? `One link holds at most ${maxSharedFiles}` : undefined}
                  onClick={() => setTogether("share")}
                >
                  <LinkIcon data-icon="inline-start" />
                  Share {selectedRows.length}
                </Button>
                <Button variant="secondary" size="lg" onClick={() => setTogether("send")}>
                  <PaperPlaneTiltIcon data-icon="inline-start" />
                  Send {selectedRows.length}
                </Button>
                <Button
                  variant="secondary"
                  size="lg"
                  className="text-destructive"
                  onClick={() => setTogether("delete")}
                >
                  <TrashIcon data-icon="inline-start" />
                  Delete {selectedRows.length}
                </Button>
              </>
            ) : (
              <>
                <ShareFileButton machine={machine} />
                <SendFilesButton machine={machine} />
              </>
            )}
          </ListToolbar>

          {!(inbox.isError && !inbox.data) && (
            <Table
              lastLine
              items={loading && !rows.length ? undefined : shown}
              rowKey={rowKey}
              rowProps={(row) => ({
                "data-selected": selected.has(rowKey(row)) || undefined,
                className: "data-selected:bg-surface",
              })}
              menu={(row, draw) => <FileMenu row={row} draw={draw} onOpen={() => setOpened(row.file.id)} />}
              placeholders={lastRows ?? 12}
              columns={[
                {
                  header: "Select",
                  head: (
                    <Checkbox
                      aria-label="Select all"
                      checked={allSelected}
                      disabled={!rows.length}
                      onCheckedChange={(on) => toggle(shown.map(rowKey), on)}
                    />
                  ),
                  className: "w-10",
                  // Above the row's download button, so ticking a box never starts a download.
                  cellClassName: "relative z-10",
                  bar: "w-4",
                  cell: (row) => (
                    <Checkbox
                      aria-label={`Select ${row.file.name}`}
                      checked={selected.has(rowKey(row))}
                      onCheckedChange={(on) => toggle([rowKey(row)], on)}
                    />
                  ),
                },
                {
                  header: "Name",
                  cellClassName: "text-foreground",
                  bar: "w-48",
                  cell: ({ file, machine }) => (
                    <>
                      <div className="flex min-w-0 items-center gap-2">
                        {file.folder ? (
                          <FolderIcon className="size-4 shrink-0 text-muted-foreground" />
                        ) : (
                          <FileIcon className="size-4 shrink-0 text-muted-foreground" />
                        )}
                        {/* Clicking a file downloads it from the machine, end-to-end encrypted; a folder opens. */}
                        <button
                          type="button"
                          onClick={() =>
                            file.folder
                              ? setOpened(file.id)
                              : downloadInboxFile(machine, workspace?.id ?? "personal", file)
                          }
                          className="truncate-x text-left font-medium trim-cap after:absolute after:inset-0"
                          title={`${file.folder ? "Open" : "Download"} ${file.name}`}
                        >
                          {file.name}
                        </button>
                        {!file.folder && (
                          <DownloadSimpleIcon className="size-3.5 shrink-0 text-muted-foreground opacity-0 transition-opacity group-hover:opacity-100 pointer-coarse:opacity-100" />
                        )}
                      </div>
                      {/* What the hidden columns say, on a phone. */}
                      <div className="mt-1 text-xs text-muted-foreground sm:hidden">
                        {inboxSize(file)} · <Time iso={file.received_at} relative />
                      </div>
                    </>
                  ),
                },
                {
                  header: "Size",
                  className: "hidden w-[10%] text-right sm:table-cell",
                  cellClassName: "tabular-nums",
                  bar: "w-12",
                  cell: ({ file }) => inboxSize(file),
                },
                {
                  header: "Received",
                  className: "hidden w-[16%] sm:table-cell",
                  bar: "w-24",
                  cell: ({ file }) => (
                    <span className="relative z-10">
                      <Time iso={file.received_at} relative />
                    </span>
                  ),
                },
              ]}
            />
          )}
          <ListPager page={page} size={cursorPageSize} total={rows.length} go={pages.go} />
          {!loading && rows.length === 0 && q && (
            <p className="py-12 text-center text-sm text-muted-foreground">No files match “{search.trim()}”</p>
          )}
          {inbox.isError && (
            <LoadError what={`${owner.alias}’s Inbox`} error={inbox.error} retry={() => inbox.refetch()} />
          )}
          {truncated && (
            <p className="text-sm text-muted-foreground">
              Showing the newest 200 files and folders of {owner.alias}’s Inbox.
            </p>
          )}
        </div>
      )}

      {openedRow && (
        <FolderDialog
          machine={openedRow.machine}
          folder={openedRow.file}
          onDownload={() => downloadInboxFile(openedRow.machine, workspace?.id ?? "personal", openedRow.file)}
          onClose={() => setOpened(null)}
        />
      )}
      {together === "share" && selectedRows.length > 0 && (
        <ShareDialog
          source={{ kind: "inbox", machine: owner, files: selectedRows.map((row) => row.file) }}
          onClose={() => setTogether(null)}
        />
      )}
      {together === "send" && selectedRows.length > 0 && (
        <SendFilesDialog
          inbox={{ machine: owner, files: selectedRows.map((row) => row.file) }}
          onClose={() => setTogether(null)}
        />
      )}
      <ConfirmAction
        open={together === "delete" && selectedRows.length > 0}
        onOpenChange={(open) => setTogether(open ? "delete" : null)}
        title={`Delete ${inboxNames(selectedRows.map((row) => row.file))}?`}
        description={`${selectedRows.length === 1 ? "It’s" : "They’re"} removed from ${owner.alias}’s Inbox. This can’t be undone.`}
        action="Delete"
        pending="Deleting…"
        mutation={{
          mutationFn: async () => {
            await Promise.all(
              selectedRows.map((row) => deleteInboxFile(row.machine.id, workspace?.id ?? "personal", row.file.id)),
            )
          },
          onSuccess: async () => {
            setSelected(new Set())
            await queryClient.invalidateQueries({ queryKey: fileKeys.inboxes })
          },
        }}
      />
    </>
  )
}

function FileMenu({
  row,
  draw,
  onOpen,
}: {
  row: Row
  draw: (menu: React.ReactNode) => React.ReactElement
  /** Shows what a folder holds. */
  onOpen: () => void
}) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const { file, machine } = row
  const [dialog, setDialog] = useShellState<"share" | "send" | "delete" | null>(
    `files/file-list.tsx:${machine.id}:${file.id}`,
    null,
  )

  const download = () => downloadInboxFile(machine, workspace?.id ?? "personal", file)

  const entries: Entry[] = [
    ...(file.folder
      ? ([
          { kind: "item", label: "Open", icon: FolderOpenIcon, onSelect: onOpen },
          { kind: "item", label: "Download", icon: DownloadSimpleIcon, onSelect: download },
        ] satisfies Entry[])
      : []),
    { kind: "item", label: "Share link…", icon: LinkIcon, onSelect: () => setDialog("share") },
    { kind: "item", label: "Send to…", icon: PaperPlaneTiltIcon, onSelect: () => setDialog("send") },
    { kind: "separator" },
    { kind: "item", label: "Delete", icon: TrashIcon, destructive: true, onSelect: () => setDialog("delete") },
  ]
  return (
    <RowMenus
      label={`Actions for ${file.name}`}
      entries={entries}
      row={draw}
      dialogs={
        <>
          {dialog === "share" && (
            <ShareDialog source={{ kind: "inbox", machine, files: [file] }} onClose={() => setDialog(null)} />
          )}
          {dialog === "send" && <SendFilesDialog inbox={{ machine, files: [file] }} onClose={() => setDialog(null)} />}
          <ConfirmAction
            open={dialog === "delete"}
            onOpenChange={(open) => setDialog(open ? "delete" : null)}
            title={`Delete ${file.name}?`}
            description={`${file.folder ? "It and everything in it are" : "It’s"} removed from ${machine.alias}’s Inbox. This can’t be undone.`}
            action="Delete"
            pending="Deleting…"
            mutation={{
              mutationFn: () => deleteInboxFile(machine.id, workspace?.id ?? "personal", file.id),
              onSuccess: async () => {
                await queryClient.invalidateQueries({ queryKey: fileKeys.inboxes })
                toast.success(`${file.name} deleted`)
              },
            }}
          />
        </>
      }
    />
  )
}

/**
 * Files teammates want to send to your machines (Team Inbox). Shown only while something waits
 * for your answer; approving lets the transfer run, declining tells the sender.
 */
function Requests({ scope }: { scope?: string | null }) {
  const workspace = useWorkspace()
  const { data: me } = useApiQuery(meQuery)
  const requests = useApiQuery({ ...requestsQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
  const waiting = (requests.data ?? []).filter(
    (request) =>
      request.status === "pending" &&
      request.recipient_account === me?.id &&
      (!scope || request.destination_machine_id === scope),
  )
  if (!waiting.length) return null
  return (
    <div className="flex flex-col gap-2">
      <SectionHeading title="Waiting for you" />
      <div className="flex flex-col divide-y divide-divider rounded-lg bg-surface px-4">
        {waiting.map((request) => (
          <RequestRow key={request.request_id} request={request} />
        ))}
      </div>
    </div>
  )
}

function RequestRow({ request }: { request: InboxRequest }) {
  const destination = useMachine(request.destination_machine_id).data?.alias ?? "your machine"
  const source = useMachine(request.source_machine_id).data?.alias ?? request.source_machine_name ?? "a teammate"
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const decide = useMutation({
    mutationFn: (decision: "approve" | "decline") => decideRequest(request, decision),
    onSuccess: async (_, decision) => {
      await queryClient.invalidateQueries({ queryKey: fileKeys.requests(workspace?.id ?? "") })
      toast.success(decision === "approve" ? `Approved; it arrives in ${destination}’s Inbox` : "Declined")
    },
    onError: (error) => errorToast("Couldn’t answer the request", error),
  })
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2 py-3 text-sm">
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <RequestFileName request={request} />
        <span className="text-xs text-muted-foreground">
          From {source} to {destination} · {formatBytes(request.total_bytes)} · expires{" "}
          <Time iso={request.expires_at} relative />
        </span>
      </div>
      <div className="flex gap-2">
        <Button variant="secondary" disabled={decide.isPending} onClick={() => decide.mutate("decline")}>
          Decline
        </Button>
        <Button disabled={decide.isPending} onClick={() => decide.mutate("approve")}>
          Approve
        </Button>
      </div>
    </div>
  )
}
