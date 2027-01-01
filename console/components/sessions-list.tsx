"use client"

import Link from "next/link"
import { useState } from "react"
import { lockVault } from "@/lib/envvault/crypto"
import type { SessionRow } from "@/lib/session-rows"
import { Button } from "@/components/button"
import { ListPager } from "@/components/list-pager"
import { ConfirmAction } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { Section } from "@/components/section"
import { Time } from "@/components/time"
import { Skeleton } from "@/components/ui/skeleton"
import { TextSkeleton } from "@/components/skeletons"

/** Shared "Where you're signed in" list for both own-accounts servers and the cloud. */
export function SessionsList({
  rows,
  error,
  retry,
  pinnedCurrent = false,
  page,
  pageSize,
  total,
  go,
  showSignOutOthers,
  signOutOthersDescription,
  signOutOneDescription,
  onSignOut,
  onSignOutOthers,
  onSignedOut,
}: {
  rows?: SessionRow[]
  error: Error | null
  retry: () => unknown
  pinnedCurrent?: boolean
  page: number
  pageSize: number
  total: number
  go: (page: number) => void
  showSignOutOthers: boolean
  signOutOthersDescription: string
  signOutOneDescription: (row: SessionRow) => string
  onSignOut: (row: SessionRow) => Promise<unknown>
  onSignOutOthers: () => Promise<unknown>
  onSignedOut: () => unknown
}) {
  const [ending, setEnding] = useState<SessionRow | "others" | null>(null)
  const loading = Array.from({ length: 2 }, (_, index) => (
    <div key={index} className="flex min-h-14 items-center justify-between gap-3 border-b border-divider">
      <div className="flex flex-col gap-1">
        <TextSkeleton className="w-32" />
        <TextSkeleton className="w-48" />
      </div>
      <Skeleton className="h-8 w-16" />
    </div>
  ))
  return (
    <Section
      title="Where you’re signed in"
      action={
        showSignOutOthers ? (
          <Button variant="outline" size="lg" onClick={() => setEnding("others")}>
            Sign out others
          </Button>
        ) : undefined
      }
    >
      {pinnedCurrent && (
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
      )}
      {!rows && error ? (
        <LoadError what="your sign-ins" error={error} retry={retry} instead={loading} />
      ) : !rows ? (
        loading
      ) : (
        rows.map((row) => (
          <div
            key={row.key}
            className="flex min-h-14 items-center justify-between gap-3 border-b border-divider py-2 text-sm sm:py-0"
          >
            <div className="flex min-w-0 flex-col">
              {row.href ? (
                <Link href={row.href} className="truncate font-medium hover:underline">
                  {row.label}
                </Link>
              ) : (
                <span className="truncate font-medium">
                  {row.label}
                  {row.current && " (this one)"}
                </span>
              )}
              <span className="text-muted-foreground sm:truncate">
                {row.detail}
                {row.detail && " · "}
                {row.timeVerb} <Time iso={row.lastUsed} relative />
                {row.count > 1 && ` · ${row.count} sign-ins`}
              </span>
            </div>
            {row.current ? (
              <form action="/auth/sign-out" method="post" onSubmit={lockVault}>
                <Button type="submit" variant="outline">
                  Sign out
                </Button>
              </form>
            ) : (
              <Button variant="outline" onClick={() => setEnding(row)}>
                Sign out
              </Button>
            )}
          </div>
        ))
      )}
      {rows && <ListPager page={page} size={pageSize} total={total} go={go} />}
      {ending && (
        <ConfirmAction
          open
          onOpenChange={(open) => !open && setEnding(null)}
          title={
            ending === "others"
              ? "Sign out everywhere else?"
              : ending.count > 1
                ? `Sign out ${ending.count} ${ending.label} sign-ins?`
                : `Sign out ${ending.label}?`
          }
          description={ending === "others" ? signOutOthersDescription : signOutOneDescription(ending)}
          action="Sign out"
          pending="Signing out…"
          mutation={{
            mutationFn: () => (ending === "others" ? onSignOutOthers() : onSignOut(ending)),
            onSuccess: () => {
              setEnding(null)
              return onSignedOut()
            },
          }}
        />
      )}
    </Section>
  )
}
