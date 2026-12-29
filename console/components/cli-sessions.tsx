"use client"

import { useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { useApiQuery } from "@/lib/api"
import { lockVault } from "@/lib/envvault/crypto"
import {
  cliSessionsPageSize,
  cliSessionsQuery,
  signOutCliSession,
  signOutOtherCliSessions,
  type CliSession,
} from "@/lib/cli-sessions"
import { usePageParam } from "@/lib/use-page-param"
import { ListPager } from "@/components/list-pager"
import { LoadError } from "@/components/load-error"
import { ConfirmAction } from "@/components/list-toolbar"
import { Section } from "@/components/section"
import { Time } from "@/components/time"
import { formatPlatform } from "@/lib/format"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"

const kinds = { desktop: "Computer", server: "Server", container: "Container", app: "Paperboat app" }

/** Sign-ins that look the same (one phone signed in several times) are one row, signed out together. */
type Device = { key: string; label: string; detail: string; machineId: string | null; lastUsed: string; ids: string[] }

function devices(sessions: CliSession[]): Device[] {
  const groups = new Map<string, Device>()
  for (const session of sessions) {
    const kind = session.machine_id ? "Machine" : kinds[session.device_type]
    const detail = `${kind} · ${formatPlatform(session.os)}`
    const key = [session.client_label, detail, session.machine_id ?? ""].join("\n")
    const lastUsed = session.last_used_at ?? session.created_at
    const group = groups.get(key)
    if (group) {
      group.ids.push(session.cli_client_session_id)
      if (lastUsed > group.lastUsed) group.lastUsed = lastUsed
    } else
      groups.set(key, {
        key,
        label: session.client_label,
        detail,
        machineId: session.machine_id,
        lastUsed,
        ids: [session.cli_client_session_id],
      })
  }
  return [...groups.values()] // the server's order: most recently used first
}

/** The account's signed-in computers and app machines (GitHub's Sessions), each one signed out from here. */
export function CliSessions() {
  const pages = usePageParam("cli-sessions")
  const query = useApiQuery(cliSessionsQuery(pages.page))
  const [ending, setEnding] = useState<Device | "others" | null>(null)
  const queryClient = useQueryClient()
  const rows = devices(query.data?.items ?? [])
  const total = query.data?.pagination.total ?? 0
  const loading = Array.from({ length: 2 }, (_, index) => (
    <div key={index} className="flex min-h-14 items-center justify-between gap-3 border-b border-divider">
      <div className="flex flex-col gap-1">
        <Skeleton className="my-0.5 h-4 w-32" />
        <Skeleton className="my-0.5 h-4 w-48" />
      </div>
      <Skeleton className="h-8 w-16" />
    </div>
  ))
  return (
    <Section
      title="Where you’re signed in"
      action={
        total > 0 && (
          <Button variant="outline" size="lg" onClick={() => setEnding("others")}>
            Sign out others
          </Button>
        )
      }
    >
      <div className="flex min-h-14 items-center justify-between gap-3 border-b border-divider text-sm">
        <div className="flex min-w-0 flex-col">
          <span className="truncate font-medium">This browser</span>
          <span className="truncate text-muted-foreground">Web console · active now</span>
        </div>
        <form action="/auth/sign-out" method="post" onSubmit={lockVault}>
          <Button type="submit" variant="outline">
            Sign out
          </Button>
        </form>
      </div>
      {query.isError ? (
        <LoadError what="your sign-ins" error={query.error} retry={() => query.refetch()} instead={loading} />
      ) : !query.data ? (
        loading
      ) : (
        rows.map((device) => (
          <div
            key={device.key}
            className="flex min-h-14 items-center justify-between gap-3 border-b border-divider text-sm"
          >
            <div className="flex min-w-0 flex-col">
              {device.machineId ? (
                <Link href={`/machines/${device.machineId}`} className="truncate font-medium hover:underline">
                  {device.label}
                </Link>
              ) : (
                <span className="truncate font-medium">{device.label}</span>
              )}
              <span className="text-muted-foreground sm:truncate">
                {device.detail} · used <Time iso={device.lastUsed} relative />
                {device.ids.length > 1 && ` · ${device.ids.length} sign-ins`}
              </span>
            </div>
            <Button variant="outline" onClick={() => setEnding(device)}>
              Sign out
            </Button>
          </div>
        ))
      )}
      {query.data && <ListPager page={pages.page} size={cliSessionsPageSize} total={total} go={pages.go} />}
      {ending && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setEnding(null)}
          title={ending === "others" ? "Sign out everywhere else?" : `Sign out ${ending.label}?`}
          description={
            ending === "others"
              ? "Every computer and app machine listed here has to sign in again. Paired machines and this browser stay signed in."
              : "It has to sign in again before it can use your account."
          }
          action="Sign out"
          pending="Signing out…"
          mutation={{
            mutationFn: async () => {
              if (ending === "others") await signOutOtherCliSessions()
              else await Promise.all(ending.ids.map(signOutCliSession))
            },
            onSuccess: () => queryClient.invalidateQueries({ queryKey: ["cli-client-sessions"] }),
          }}
        />
      )}
    </Section>
  )
}
