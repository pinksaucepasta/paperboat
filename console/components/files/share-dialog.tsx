"use client"

import { FileIcon, FolderIcon, UploadSimpleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { clientConfigQuery, useApiQuery, useMachines, useWorkspace, type Machine } from "@/lib/api"
import { inboxNames, shareInboxFiles, sharedTooLarge, pickHost, shareNewFiles, type InboxFile } from "@/lib/files"
import { formatBytes } from "@/lib/format"
import { opensInBrowser } from "@/lib/tunnels"
import { viewerListProblem } from "@/lib/viewer-access"
import { AccessList } from "@/components/access-list"
import { Choice } from "@/components/choice"
import { canUpload } from "@/components/files/destinations"
import {
  AudienceChoice,
  audienceOf,
  modeFor,
  useBrowserGated,
  type Audience,
  type Mode,
} from "@/components/tunnels/free-browser-gate"
import { canTunnel } from "@/components/tunnels/machine-choice"
import { Starting } from "@/components/tunnels/starting"
import { FileDropZone } from "@/components/file-drop"
import { countItems, isFolder } from "@/lib/folder-upload"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { ErrorMessage } from "@/components/error-reference"
import { TextButton } from "@/components/text-button"
import { useShellState } from "@/lib/use-shell-state"

/*
 * Share a file or folder as a link (like Vercel's drop.new), from the Files page: a new file dropped here, or one
 * already in a machine's Inbox ("Share link" in its row menu). The machine, who can open it and when it ends
 * are filled-in rows above the drop zone, so dropping is the only step. The links are temporary tunnels, so they stay
 * listed under Tunnels.
 */

const lifetimes = [
  { hours: 1, label: "In 1 hour" },
  { hours: 8, label: "In 8 hours" },
  { hours: 24, label: "In 24 hours" },
]

/**
 * Where a new file is hosted. Machines today; "Team storage" will be one more kind in this list, with its own
 * entry in `host` below (the compiler asks for it) and nothing else changing in the dialog.
 */
type Destination = { kind: "machine"; id: string; label: string; platform: string }
const destinationValue = (destination: Destination) => `${destination.kind}:${destination.id}`
// A machine hosts a share when it can run tunnels, receive files and carry the terminal connection the upload rides.
const destinationsOf = (machines: Machine[]): Destination[] =>
  machines
    .filter((machine) => canTunnel(machine) && canUpload(machine))
    .map((machine) => ({ kind: "machine", id: machine.id, label: machine.alias, platform: machine.platform }))

type HostInput = { files: File[]; workspace: string; access: Mode; people: string[]; hours: number }
const host: Record<
  Destination["kind"],
  (
    destination: Destination,
    input: HostInput,
    onProgress: (fraction: number) => void,
  ) => ReturnType<typeof shareNewFiles>
> = {
  machine: (destination, input, onProgress) => shareNewFiles({ ...input, machine: destination }, onProgress),
}

const rememberedKey = "paperboat:share-file-destination"
function rememberedDestination(): string | null {
  try {
    return localStorage.getItem(rememberedKey)
  } catch {
    return null
  }
}
function rememberDestination(value: string) {
  try {
    localStorage.setItem(rememberedKey, value)
  } catch {
    // Blocked storage: the next share starts from the default destination.
  }
}

export type ShareSource =
  /** New files: dropped or chosen in the dialog, or `files` already in hand. `machine` is the page's machine, if any. */
  | { kind: "upload"; machine?: Machine; files?: File[] }
  /** Files and folders already in this machine's Inbox, all in one link. */
  | { kind: "inbox"; machine: Pick<Machine, "id" | "alias">; files: InboxFile[] }

export function ShareFileButton({ machine }: { machine?: Machine }) {
  const [open, setOpen] = useShellState("files/share-dialog.tsx:open", false)
  return (
    <>
      <Button variant="secondary" size="lg" onClick={() => setOpen(true)}>
        <UploadSimpleIcon data-icon="inline-start" />
        Share a file or folder
      </Button>
      {open && <ShareDialog source={{ kind: "upload", machine }} onClose={() => setOpen(false)} />}
    </>
  )
}

const nameOf = (files: File[]) => (files.length === 1 ? files[0].name : countItems(files))

type Shared = { id: string; hostName: string; name: string; opens: boolean }

/** The one share dialog: the same rows of defaults and the same going-live step for a new file and an Inbox file. */
export function ShareDialog({ source, onClose }: { source: ShareSource; onClose: () => void }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  // The workspace's default for new tunnels, which a shared file's link is; it closes for a workspace not known yet.
  const [chosenAccess, setAudience] = useShellState<Audience | undefined>("files/share-dialog.tsx:access", undefined)
  const gated = useBrowserGated()
  const usual = workspace?.default_access.tunnels ?? "private"
  const audience = chosenAccess ?? audienceOf(usual, gated)
  const [people, setPeople] = useShellState<string[]>("files/share-dialog.tsx:people", [])
  const [hours, setHours] = useShellState("files/share-dialog.tsx:hours", 24)
  const [shared, setShared] = useShellState<Shared>("files/share-dialog.tsx:shared")
  const cancel = useRef<() => void>(undefined)
  const done = (next: Shared) => {
    setShared(next)
    void queryClient.invalidateQueries({ queryKey: ["tunnels"] })
  }
  const settings = {
    access: modeFor[audience],
    audience,
    people: audience === "people" ? people : [],
    gated,
    hours,
    setAudience,
    setPeople,
    setHours,
  }
  return (
    <Dialog
      open
      onOpenChange={(next) => {
        if (next) return
        cancel.current?.()
        onClose()
      }}
    >
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {source.kind === "inbox" ? `Share ${inboxNames(source.files)}` : "Share a file or folder"}
          </DialogTitle>
        </DialogHeader>
        {shared ? (
          <Starting
            id={shared.id}
            machineName={shared.hostName}
            label={shared.name}
            note={shared.opens ? "Opens in the browser." : "Downloads when opened."}
            onDone={onClose}
          />
        ) : source.kind === "upload" ? (
          <UploadBody
            source={source}
            settings={settings}
            onShared={done}
            registerCancel={(fn) => (cancel.current = fn)}
          />
        ) : (
          <InboxBody source={source} settings={settings} onShared={done} onCancel={onClose} />
        )}
      </DialogContent>
    </Dialog>
  )
}

type Settings = {
  access: Mode
  audience: Audience
  /** Who else can open it: only for "People I choose". */
  people: string[]
  gated: boolean
  hours: number
  setAudience: (value: Audience) => void
  setPeople: (value: string[]) => void
  setHours: (value: number) => void
}

/** One choice, labelled above like every dialog's fields. */
function Setting({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <Field className="min-w-0 gap-1.5">
      <FieldLabel>{label}</FieldLabel>
      {children}
    </Field>
  )
}

/** Who can open it and when it ends: the two defaults both kinds of share have. */
function SettingsRows({ settings }: { settings: Settings }) {
  const problem = viewerListProblem(settings.people)
  const teamDefault = useWorkspace()?.default_access.tunnels === "team"
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_minmax(0,9rem)] gap-3">
      <Setting label="Who can open it">
        <AudienceChoice
          field
          name="share-file"
          value={settings.audience}
          gated={settings.gated}
          onChange={settings.setAudience}
          team={teamDefault}
        />
      </Setting>
      <Setting label="Ends">
        <Choice
          field
          name="share-file-ends"
          title="Ends"
          value={String(settings.hours)}
          options={lifetimes.map(({ hours, label }) => ({ value: String(hours), label }))}
          onChange={(value) => settings.setHours(Number(value))}
        />
      </Setting>
      {settings.audience === "people" && (
        <div className="col-span-2">
          <AccessList
            entries={settings.people}
            onChange={settings.setPeople}
            disabled={false}
            hint="They sign in with a verified email. With nobody listed, only you can open it."
          />
          {problem && <FieldError className="mt-1">{problem}</FieldError>}
        </div>
      )}
    </div>
  )
}

function InboxBody({
  source,
  settings,
  onShared,
  onCancel,
}: {
  source: Extract<ShareSource, { kind: "inbox" }>
  settings: Settings
  onShared: (shared: Shared) => void
  onCancel: () => void
}) {
  const workspace = useWorkspace()
  const [first, ...more] = source.files
  const listed = more.length > 0 || Boolean(first.folder)
  const opens = listed || opensInBrowser({ name: first.name, type: "" })
  const maxBytes = useApiQuery(clientConfigQuery).data?.shared_file_max_bytes
  const share = useMutation({
    mutationFn: async () => {
      const tooLarge = sharedTooLarge(source.files, maxBytes)
      if (tooLarge) throw new Error(tooLarge)
      return shareInboxFiles(
        source.machine.id,
        source.files.map((file) => file.id),
        {
          access: settings.access,
          people: settings.people,
          hours: settings.hours,
          workspace: workspace?.id ?? "personal",
        },
      )
    },
    onSuccess: (id) =>
      onShared({
        id,
        hostName: source.machine.alias,
        name: inboxNames(source.files),
        opens,
      }),
  })
  return (
    <>
      <SettingsRows settings={settings} />
      <p className="text-xs text-muted-foreground">
        {listed
          ? "It opens as a page that lists the files and downloads them all as a zip."
          : opens
            ? "It opens in the browser."
            : "It downloads when opened."}{" "}
        {source.machine.alias} serves it while the link lasts.
      </p>
      {share.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={share.error} />
        </p>
      )}
      <DialogFooter>
        <Button variant="secondary" size="lg" onClick={onCancel} disabled={share.isPending}>
          Cancel
        </Button>
        <Button size="lg" onClick={() => share.mutate()} disabled={share.isPending}>
          {share.isPending ? "Creating…" : "Create link"}
        </Button>
      </DialogFooter>
    </>
  )
}

function UploadBody({
  source,
  settings,
  onShared,
  registerCancel,
}: {
  source: Extract<ShareSource, { kind: "upload" }>
  settings: Settings
  onShared: (shared: Shared) => void
  registerCancel: (cancel: (() => void) | undefined) => void
}) {
  const workspace = useWorkspace()
  const machines = useMachines(true)
  const destinations = destinationsOf(machines.data ?? [])
  const [chosen, setChosen] = useShellState<string | null>("files/share-dialog.tsx:chosen", () =>
    source.machine ? `machine:${source.machine.id}` : rememberedDestination(),
  )
  const destination = pickHost(destinations, (entry) => destinationValue(entry) === chosen, Boolean(source.machine))
  const [files, setFiles] = useShellState<File[]>("files/share-dialog.tsx:files")
  const [progress, setProgress] = useState(0)
  const [error, setError] = useState<Error>()
  const cancel = useRef<() => void>(undefined)
  const maxBytes = useApiQuery(clientConfigQuery).data?.shared_file_max_bytes

  const start = (next: File[]) => {
    if (!destination) return
    const tooLarge = sharedTooLarge(next, maxBytes)
    if (tooLarge) return setError(new Error(tooLarge))
    setFiles(next)
    setError(undefined)
    setProgress(0)
    rememberDestination(destinationValue(destination))
    const upload = host[destination.kind](
      destination,
      {
        files: next,
        workspace: workspace?.id ?? "personal",
        access: settings.access,
        people: settings.people,
        hours: settings.hours,
      },
      setProgress,
    )
    cancel.current = upload.cancel
    registerCancel(upload.cancel)
    upload.done.then(
      (id) => {
        registerCancel(undefined)
        onShared({
          id,
          hostName: destination.label,
          name: nameOf(next),
          opens: next.length > 1 || isFolder(next[0]) || opensInBrowser(next[0]),
        })
      },
      (failure: Error) => {
        registerCancel(undefined)
        setFiles(undefined)
        setError(failure)
      },
    )
  }

  // Files in hand (dropped on a page) start as soon as there's somewhere to host it.
  const started = useRef(false)
  useEffect(() => {
    if (!source.files?.length || started.current || !destination) return
    started.current = true
    start(source.files)
  })

  if (files) {
    const Icon = files.some(isFolder) ? FolderIcon : FileIcon
    return (
      <div className="flex flex-col gap-3 py-2">
        <div className="flex min-w-0 items-center gap-3 rounded-lg bg-surface p-3 text-sm">
          <Icon className="size-5 shrink-0 text-muted-foreground" />
          <span className="min-w-0 flex-1 truncate font-medium">{nameOf(files)}</span>
          <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
            {formatBytes(files.reduce((sum, file) => sum + file.size, 0))}
          </span>
        </div>
        <div className="h-1.5 overflow-hidden rounded-full bg-muted">
          <div className="h-full bg-primary transition-[width]" style={{ width: `${Math.round(progress * 100)}%` }} />
        </div>
        <div className="flex items-center justify-between text-xs text-muted-foreground">
          <span role="status">
            {progress < 1
              ? `Sending to ${destination?.label ?? "the machine"}… ${Math.round(progress * 100)}%`
              : "Going live…"}
          </span>
          <TextButton
            onClick={() => cancel.current?.()}
            className="underline-offset-4 hover:text-foreground hover:underline"
          >
            Cancel
          </TextButton>
        </div>
      </div>
    )
  }

  return (
    <>
      {/* The defaults, each changeable in place; dropping is the only required step. */}
      <div className="flex flex-col gap-4">
        <Setting label="Machine">
          <Choice
            field
            name="share-file-machine"
            title="Machine"
            min={1}
            label={
              destination?.label ?? (machines.isPending ? "Loading…" : (source.machine?.alias ?? "No machine online"))
            }
            value={destination ? destinationValue(destination) : ""}
            options={destinations.map((entry) => ({ value: destinationValue(entry), label: entry.label }))}
            onChange={setChosen}
          />
        </Setting>
        <SettingsRows settings={settings} />
      </div>
      <FileDropZone action="share" disabled={!destination} onFiles={start} />
      {error ? (
        <p className="text-sm text-destructive">
          <ErrorMessage error={error} />
        </p>
      ) : (
        <p className="text-xs text-muted-foreground">
          {destination
            ? "A folder, or several files, open as a page that lists them. Web pages, Markdown, PDFs and images open in the browser; other files download."
            : source.machine
              ? `${source.machine.alias} cannot host files right now. Bring it online to share.`
              : "No machine can host files right now. Bring a machine online to share."}
        </p>
      )}
    </>
  )
}
