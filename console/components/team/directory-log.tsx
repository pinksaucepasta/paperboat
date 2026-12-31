"use client"

import { useInfiniteQuery } from "@tanstack/react-query"
import { useState } from "react"
import { companyLogQuery, type CompanyLogEntry } from "@/lib/identity"
import { ListPager } from "@/components/list-pager"
import { LoadError } from "@/components/load-error"
import { Section } from "@/components/section"
import { Time } from "@/components/time"
import { Skeleton } from "@/components/ui/skeleton"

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

/** What the company's provider sent in the last 30 days, and why something was refused. */
export function DirectoryLog({ team }: { team: string }) {
  const [page, setPage] = useState(1)
  const log = useInfiniteQuery(companyLogQuery(team, size))
  const entries = log.data?.pages[page - 1]?.items
  if (entries?.length === 0) return null
  return (
    <Section
      title="From your provider"
      info={{ title: "From your provider", body: "What it sent in the last 30 days, and sign-ins that failed." }}
    >
      {log.isError && !log.data ? (
        <LoadError what="what your provider sent" error={log.error} retry={() => log.refetch()} />
      ) : (
        (entries ?? [undefined, undefined, undefined]).map((entry, index) =>
          entry ? (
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
              {!entry.ok && <span className="text-destructive">{entry.answer}</span>}
            </div>
          ) : (
            <div key={index} className="border-b border-divider py-3">
              <Skeleton className="h-4 w-64" />
            </div>
          ),
        )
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
