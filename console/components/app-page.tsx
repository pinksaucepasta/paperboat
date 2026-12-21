"use client"

import { CheckIcon, CircleNotchIcon, PencilSimpleIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { toast } from "sonner"
import { useApiQuery } from "@/lib/api"
import { appQuery, renameApp, type AppDevice } from "@/lib/apps"
import { signOutCliSession } from "@/lib/cli-sessions"
import { formatPlatform } from "@/lib/format"
import { useShellState } from "@/lib/use-shell-state"
import { StatusDot } from "@/components/machine-status"
import { Detail } from "@/components/machine-overview"
import { DeviceIcon } from "@/components/device-icon"
import { ConfirmAction } from "@/components/list-toolbar"
import { CrumbLink, Crumb, PageHeader } from "@/components/page-header"
import { DangerZone, SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { ErrorMessage } from "@/components/error-reference"

/** The device an app is shown as: its Android logo, or the phone glyph for any other platform. */
export const appIconType = (app: Pick<AppDevice, "platform">) => (app.platform === "android" ? "android" : "phone")

/**
 * A signed-in phone's page, laid out like a machine's Overview with only what applies to a phone: its name (renamed
 * in place), what it is and when it was last open, and signing it out. A phone hosts nothing, so it has no terminals,
 * tunnels, previews or network.
 */
export function AppPage({ id }: { id: string }) {
  const query = useApiQuery(appQuery(id))
  const app = query.data
  return (
    <>
      <PageHeader>
        <CrumbLink href="/">Machines</CrumbLink>
        {app ? <Crumb>{app.label}</Crumb> : <Skeleton className="my-0.5 h-4 w-24" />}
      </PageHeader>
      <main className="mx-auto flex w-full max-w-6xl flex-1 flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
        {query.isError ? (
          <div className="flex flex-col items-center gap-4 py-24 text-center text-sm text-muted-foreground">
            <ErrorMessage error={query.error} />
            <Button variant="outline" size="sm" render={<Link href="/" />} nativeButton={false}>
              All machines
            </Button>
          </div>
        ) : app ? (
          <Loaded app={app} />
        ) : (
          <Skeleton className="h-64 w-full" />
        )}
      </main>
    </>
  )
}

function Loaded({ app }: { app: AppDevice }) {
  const router = useRouter()
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useShellState("app-page.tsx:confirming", false)
  return (
    <>
      <AppTitle app={app} />
      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          <Detail label="Name">{app.label}</Detail>
          <Detail label="Type">Paperboat app</Detail>
          <Detail label="Platform">{app.platform && formatPlatform(app.platform)}</Detail>
          <Detail label="Last seen">
            {app.online ? "Connected" : app.last_seen_at && <Time iso={app.last_seen_at} relative />}
          </Detail>
        </dl>
      </section>
      <DangerZone
        title="Sign out this device"
        description="It loses access right away and has to sign in again."
        action="Sign out"
        onAction={() => setConfirming(true)}
      >
        {confirming && (
          <ConfirmAction
            open
            onOpenChange={(open) => !open && setConfirming(false)}
            title={`Sign out ${app.label}?`}
            description="It loses access right away. Sign in again from the app to use it."
            action="Sign out"
            pending="Signing out…"
            mutation={{
              mutationFn: () => signOutCliSession(app.id),
              onSuccess: async () => {
                toast.success(`${app.label} signed out`)
                await queryClient.invalidateQueries({ queryKey: ["machines"] })
                await queryClient.invalidateQueries({ queryKey: ["cli-client-sessions"] })
                router.push("/")
              },
            }}
          />
        )}
      </DangerZone>
    </>
  )
}

const inPlace =
  "h-auto rounded-none border-0 border-b border-dashed border-border bg-transparent px-0 shadow-none focus-visible:border-ring focus-visible:ring-0 dark:bg-transparent"

/** The icon, the name (a pencil on hover renames it in place) and the status dot. */
function AppTitle({ app }: { app: AppDevice }) {
  const [editing, setEditing] = useShellState("app-page.tsx:editing", false)
  const queryClient = useQueryClient()
  const [name, setName] = useShellState("app-page.tsx:name", app.label)
  const final = name.trim()
  const save = useMutation({
    mutationFn: () => renameApp(app.id, final),
    onSuccess: async (renamed) => {
      queryClient.setQueryData(appQuery(app.id).queryKey, renamed)
      await queryClient.invalidateQueries({ queryKey: ["machines"] })
      setEditing(false)
    },
  })
  const submit = () => (final === app.label ? setEditing(false) : final && save.mutate())
  if (!editing)
    return (
      <div className="group/title flex min-w-0 items-center gap-1">
        <DeviceIcon type={appIconType(app)} className="mr-1 size-6" />
        <h1 className="truncate font-heading text-2xl font-semibold tracking-tight">{app.label}</h1>
        <span className="ml-1.5 inline-flex" aria-label={app.online ? "Connected" : "Offline"}>
          <StatusDot online={app.online} />
        </span>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="Rename"
          onClick={() => {
            setName(app.label)
            setEditing(true)
          }}
          className="text-muted-foreground opacity-0 transition-opacity group-hover/title:opacity-100 focus-visible:opacity-100 max-md:opacity-100"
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
          className={`${inPlace} w-auto min-w-0 max-w-full py-0 font-heading text-2xl font-semibold tracking-tight md:text-2xl`}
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
