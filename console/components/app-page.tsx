"use client"

import { CheckIcon, CircleNotchIcon, PencilSimpleIcon, UploadSimpleIcon, XIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { ApiError, useApiQuery } from "@/lib/api"
import { appQuery, appSystem, waitingFiles, type AppDevice } from "@/lib/apps"
import { formatBytes } from "@/lib/format"
import { useRemember } from "@/lib/recents"
import { useShellState } from "@/lib/use-shell-state"
import { AppDot, SignOutApp, useRenameApp } from "@/components/app-rows"
import { Detail } from "@/components/machine-overview"
import { DeviceIcon, appIconType } from "@/components/device-icon"
import { SendFilesButton } from "@/components/files/file-dialogs"
import { InfoTip } from "@/components/info-tip"
import { LoadError } from "@/components/load-error"
import { CrumbLink, Crumb, PageHeader } from "@/components/page-header"
import { DangerZone, SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { ErrorMessage } from "@/components/error-reference"

/**
 * A signed-in phone's page, laid out like a machine's Overview with only what applies to a phone: its name (renamed
 * in place), Send files where a machine has New terminal, what it is and what waits for it, and signing it out. A phone
 * hosts nothing, so it has no terminals, tunnels, previews or network.
 */
export function AppPage({ id }: { id: string }) {
  const query = useApiQuery(appQuery(id))
  const app = query.data
  const missing = query.error instanceof ApiError && query.error.status === 404
  useRemember(app && { type: "phone", id: app.id, name: app.label, href: `/apps/${app.id}` })
  return (
    <>
      <PageHeader>
        <CrumbLink href="/">Machines</CrumbLink>
        {app ? <Crumb>{app.label}</Crumb> : !query.isError && <Skeleton className="my-0.5 h-4 w-24" />}
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
        {app ? (
          <Loaded app={app} />
        ) : missing ? (
          <div className="flex flex-col items-center gap-4 py-24 text-center text-sm text-muted-foreground">
            This device is signed out.
            <Button variant="outline" size="lg" render={<Link href="/" />} nativeButton={false}>
              All machines
            </Button>
          </div>
        ) : query.isError ? (
          <LoadError what="this device" error={query.error} retry={() => query.refetch()} />
        ) : (
          <Loading />
        )}
      </main>
    </>
  )
}

const detailLabels = ["Name", "Model", "OS", "App version", "Last seen", "Signed in", "Files waiting", "Device ID"]

/** The loaded page's title row and details, with placeholders for the values. */
function Loading() {
  return (
    <>
      <div className="flex items-start gap-4">
        <Skeleton className="my-1 h-6 w-48" />
        <Button variant="secondary" size="lg" tabIndex={-1} aria-hidden className="pointer-events-none ml-auto">
          <UploadSimpleIcon data-icon="inline-start" />
          Send files
        </Button>
      </div>
      <Details>
        {detailLabels.map((label) => (
          <Detail key={label} label={label}>
            <Skeleton className="h-4 w-32 max-w-full" />
          </Detail>
        ))}
      </Details>
    </>
  )
}

function Details({ children }: { children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title="Details" />
      <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">{children}</dl>
    </section>
  )
}

function Loaded({ app }: { app: AppDevice }) {
  const router = useRouter()
  const [confirming, setConfirming] = useShellState("app-page.tsx:confirming", false)
  return (
    <>
      <div className="flex flex-wrap items-start gap-4">
        <div className="flex min-w-0 flex-1 basis-60 flex-col">
          <AppTitle app={app} />
        </div>
        {app.capabilities.includes("file_receive") && <SendFilesButton app={app} variant="secondary" />}
      </div>
      <Details>
        <Detail label="Name">{app.label}</Detail>
        {/* What the app reports itself; an app that has not yet leaves the row out rather than empty. */}
        {app.model && <Detail label="Model">{app.model}</Detail>}
        <Detail label="OS">{appSystem(app)}</Detail>
        {app.app_version && (
          <Detail label="App version" mono>
            {app.app_version}
          </Detail>
        )}
        <Detail label="Last seen">
          {app.online ? "Connected" : app.last_seen_at && <Time iso={app.last_seen_at} relative />}
        </Detail>
        <Detail label="Signed in">
          <Time iso={app.signed_in_at} />
        </Detail>
        <Detail label="Files waiting">
          {app.waiting_files === 0 ? (
            "None"
          ) : (
            <span className="inline-flex max-w-full items-center gap-1.5">
              <span className="truncate">
                {waitingFiles(app)} ({formatBytes(app.waiting_bytes)}) on {app.waiting_on.join(", ")}
              </span>
              <InfoTip label="About waiting files">
                Open Paperboat on {app.label} to receive them. The machine that holds them must be online.
              </InfoTip>
            </span>
          )}
        </Detail>
        <Detail label="Device ID" mono copy={app.id}>
          {app.id}
        </Detail>
      </Details>
      <DangerZone
        title="Sign out this device"
        description="It loses access right away and has to sign in again."
        action="Sign out"
        onAction={() => setConfirming(true)}
      >
        {confirming && <SignOutApp app={app} onClose={() => setConfirming(false)} onDone={() => router.push("/")} />}
      </DangerZone>
    </>
  )
}

const inPlace =
  "h-auto rounded-none border-0 border-b border-dashed border-border bg-transparent px-0 shadow-none focus-visible:border-ring focus-visible:ring-0 dark:bg-transparent"

/** The icon, the name (a pencil on hover renames it in place) and the status dot. */
function AppTitle({ app }: { app: AppDevice }) {
  const [editing, setEditing] = useShellState("app-page.tsx:editing", false)
  const [name, setName] = useShellState("app-page.tsx:name", app.label)
  const final = name.trim()
  const save = useRenameApp(app, () => setEditing(false))
  const submit = () => (final === app.label ? setEditing(false) : final && save.mutate(final))
  if (!editing)
    return (
      <div className="group/title flex min-w-0 items-center gap-1">
        <DeviceIcon type={appIconType(app)} className="mr-1 size-6" />
        <h1 className="min-w-0 font-heading text-2xl font-semibold tracking-tight wrap-anywhere">{app.label}</h1>
        <AppDot app={app} letters={/^[a-z]/.test(app.label) ? "small" : undefined} className="ml-1.5 text-2xl" />
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="Rename"
          onClick={() => {
            setName(app.label)
            setEditing(true)
          }}
          className="text-muted-foreground opacity-0 transition-opacity group-hover/title:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
        >
          <PencilSimpleIcon className="size-4" />
        </Button>
      </div>
    )
  return (
    <form
      className="flex min-w-0 flex-col gap-1"
      onSubmit={(event) => {
        event.preventDefault()
        submit()
      }}
      onKeyDown={(event) => event.key === "Escape" && !save.isPending && setEditing(false)}
    >
      <div className="flex min-w-0 items-center gap-1">
        <DeviceIcon type={appIconType(app)} className="mr-1 size-6" />
        <Input
          autoFocus
          aria-label="Name"
          value={name}
          maxLength={120}
          onChange={(event) => setName(event.target.value)}
          aria-invalid={!final}
          size={Math.max(name.length, 4)}
          className={`${inPlace} w-auto max-w-full min-w-0 py-0 font-heading text-2xl font-semibold tracking-tight md:text-2xl`}
          autoComplete="off"
          spellCheck={false}
        />
        <Button type="submit" variant="ghost" size="icon-sm" aria-label="Save" disabled={!final || save.isPending}>
          {save.isPending ? <CircleNotchIcon className="size-4 animate-spin" /> : <CheckIcon className="size-4" />}
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label="Cancel"
          onClick={() => setEditing(false)}
          disabled={save.isPending}
        >
          <XIcon className="size-4" />
        </Button>
      </div>
      {save.isError && (
        <p className="text-xs text-destructive">
          <ErrorMessage error={save.error} />
        </p>
      )}
    </form>
  )
}
