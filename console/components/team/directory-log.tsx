"use client"

import { useInfiniteQuery } from "@tanstack/react-query"
import { useState } from "react"
import { companyLogQuery, type CompanyLogEntry } from "@/lib/identity"
import { ListPager } from "@/components/list-pager"
import { LoadError } from "@/components/load-error"
import { Section } from "@/components/section"
import { Time } from "@/components/time"
import { TextSkeleton } from "@/components/skeletons"
import { useCount } from "@/lib/last-count"

const actions: Partial<Record<CompanyLogEntry["action"], string>> = {
  sign_in: "Sign-in",
  directory_read: "Read",
  user_created: "Person added",
  user_changed: "Person changed",
  user_deactivated: "Person deactivated",
  user_removed: "Person removed",
  user_read: "Person asked for",
  group_created: "Group added",
  group_changed: "Group changed",
  group_removed: "Group removed",
  group_read: "Group asked for",
}
const size = 10

const heading = {
  title: "From your provider",
  info: { title: "From your provider", body: "What it sent in the last 30 days, and sign-ins that failed." },
}

/** As many lines as last time. */
function LoadingLines() {
  return Array.from({ length: useCount("provider-log", undefined, 3) }, (_, row) => (
    <div key={row} className="flex items-baseline justify-between gap-4 border-b border-divider py-2.5">
      <TextSkeleton className="w-64" />
      <TextSkeleton className="w-20" />
    </div>
  ))
}

/** The section before it is known whether the team has it. */
export const LoadingLog = () =>
  useCount("provider-log", undefined, 3) > 0 && (
    <Section {...heading}>
      <LoadingLines />
    </Section>
  )

/** What the company's provider sent in the last 30 days, and why something was refused. */
export function DirectoryLog({ team }: { team: string }) {
  const [page, setPage] = useState(1)
  const log = useInfiniteQuery(companyLogQuery(team, size))
  const entries = log.data?.pages[page - 1]?.items
  if (useCount("provider-log", page === 1 ? entries?.length : undefined, 3) === 0 && !entries?.length && !log.isError)
    return null
  return (
    <Section {...heading}>
      {log.isError && !log.data ? (
        <LoadError what="what your provider sent" error={log.error} retry={() => log.refetch()} />
      ) : !entries ? (
        <LoadingLines />
      ) : (
        entries.map((entry, index) => (
          <div key={index} className="flex flex-col gap-0.5 border-b border-divider py-2.5 text-sm">
            <div className="flex items-baseline justify-between gap-4">
              <span className="flex min-w-0 flex-wrap gap-x-2">
                <span>{actions[entry.action] ?? "Request"}</span>
                <span className="min-w-0 truncate text-muted-foreground" title={entry.subject}>
                  {entry.subject}
                </span>
              </span>
              <span className="shrink-0 text-muted-foreground">
                <Time iso={entry.at} relative />
              </span>
            </div>
            {!entry.ok && <span className="block text-destructive first-letter:uppercase">{entry.answer}</span>}
          </div>
        ))
      )}
      {log.isFetchNextPageError && (
        <LoadError what="the next page" error={log.error} retry={() => log.fetchNextPage()} />
      )}
      <ListPager
        page={page}
        size={size}
        count={entries?.length}
        more={page < (log.data?.pages.length ?? 0) || log.hasNextPage}
        go={async (next) => {
          if (next > (log.data?.pages.length ?? 0) && (await log.fetchNextPage()).isError) return
          setPage(next)
        }}
      />
    </Section>
  )
}
