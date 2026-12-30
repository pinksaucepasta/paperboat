"use client"

import { useQueryClient } from "@tanstack/react-query"
import { useApiQuery } from "@/lib/api"
import { cliSessionsPageSize, cliSessionsQuery, signOutCliSession, signOutOtherCliSessions } from "@/lib/cli-sessions"
import { groupCliSessions } from "@/lib/session-rows"
import { usePageParam } from "@/lib/use-page-param"
import { SessionsList } from "@/components/sessions-list"

/** The account's signed-in computers and app machines (GitHub's Sessions), each one signed out from here. */
export function CliSessions() {
  const pages = usePageParam("cli-sessions")
  const query = useApiQuery(cliSessionsQuery(pages.page))
  const queryClient = useQueryClient()
  const rows = query.data ? groupCliSessions(query.data.items) : undefined
  const total = query.data?.pagination.total ?? 0
  return (
    <SessionsList
      rows={rows}
      error={query.error}
      retry={() => query.refetch()}
      pinnedCurrent
      page={pages.page}
      pageSize={cliSessionsPageSize}
      total={total}
      go={pages.go}
      showSignOutOthers={total > 0}
      signOutOthersDescription="Every computer and app machine listed here has to sign in again. Paired machines and this browser stay signed in."
      signOutOneDescription={(row) =>
        row.count > 1
          ? "They have to sign in again before they can use your account."
          : "It has to sign in again before it can use your account."
      }
      onSignOut={(row) => Promise.all(row.ids.map(signOutCliSession))}
      onSignOutOthers={signOutOtherCliSessions}
      onSignedOut={() => queryClient.invalidateQueries({ queryKey: ["cli-client-sessions"] })}
    />
  )
}
