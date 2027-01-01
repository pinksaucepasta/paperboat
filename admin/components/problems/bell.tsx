"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { BellEmpty, BellMenu } from "@/components/bell-menu"
import { BellRow } from "@/components/bell-row"
import { Button } from "@/components/button"
import { errorToastOf } from "@/components/error-reference"
import { operatorAction, useApiQuery, useCan, type Data } from "@/lib/api"
import { isRead, marksAfter, type BellMark } from "@/lib/bell"
import { useOpenProblems } from "@/lib/problems"
import { idempotencyKey } from "@/lib/request"

const bellKey = ["admin-bell"]
const dots = { now: "bg-destructive", today: "bg-warning", later: "bg-muted-foreground/35" }
const linkClass = "rounded-sm outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"

/** The header's bell, on every page: the operator's own notices, and what is wrong now for the roles that see it. */
export function ProblemsBell() {
  const operate = useCan("operate")
  const problems = useOpenProblems()
  const bell = useApiQuery<Data<"/v1/admin/bell">>(bellKey, "/v1/admin/bell", 60_000)
  const client = useQueryClient()
  const mark = useMutation({
    // With the problems not known, the marks of the others stay.
    mutationFn: (marks: BellMark[]) =>
      operatorAction(
        "PUT",
        "/v1/admin/bell/read",
        { target: "bell", key: idempotencyKey() },
        { marks, complete: !operate || problems.open !== undefined },
      ),
    onMutate: (marks) => client.setQueryData<Data<"/v1/admin/bell">>(bellKey, (old) => old && { ...old, read: marks }),
    onError: errorToastOf,
    onSettled: () => client.invalidateQueries({ queryKey: bellKey }),
  })

  const read = bell.data?.read ?? []
  const notices = (bell.data?.notices ?? []).map((n) => ({
    ...n,
    mark: { key: n.id, since: n.sent_at, level: "later" as const },
  }))
  const open = (operate ? (problems.open ?? []) : []).map((p) => ({
    ...p,
    mark: { key: p.key, since: new Date(p.since).toISOString(), level: p.level },
  }))
  const all = [...notices, ...open].map((e) => e.mark)
  // Read problems leave the bell; Overview still lists them.
  const unreadProblems = open.filter((p) => !isRead(p.mark, read))
  const unread = [...notices, ...unreadProblems].map((e) => e.mark).filter((m) => !isRead(m, read))
  // Before the marks are here everything would look unread.
  const loading = bell.isPending || (operate && problems.open === undefined && !problems.query.isError)
  const failed = bell.isError || (operate && problems.open === undefined && problems.query.isError)
  const markRead = (entries: BellMark[]) => mark.mutate(marksAfter(all, read, entries))
  const onRead = (entry: BellMark) => (bell.data ? () => markRead([entry]) : undefined)

  return (
    <BellMenu label={operate ? "Notices and problems" : "Notices"} total={loading ? 0 : unread.length} waiting="unread">
      {loading || (!notices.length && !unreadProblems.length) ? (
        <BellEmpty>
          {loading
            ? "Loading…"
            : failed
              ? "Couldn’t load everything"
              : open.length
                ? "Nothing new"
                : operate
                  ? "Nothing is wrong right now"
                  : "Nothing new"}
        </BellEmpty>
      ) : (
        <div className="flex flex-col">
          {failed && <p className="pb-2 text-muted-foreground">Couldn’t load everything</p>}
          {bell.data && unread.length > 0 && (
            <Button
              variant="secondary"
              className="self-start"
              disabled={mark.isPending}
              onClick={() => markRead(unread)}
            >
              Mark all as read
            </Button>
          )}
          {notices.map((n) => (
            <BellRow
              key={n.id}
              read={isRead(n.mark, read)}
              title={n.title}
              body={n.body}
              at={n.sent_at}
              link={
                n.link_url && (
                  <span onClickCapture={() => !isRead(n.mark, read) && bell.data && markRead([n.mark])}>
                    <Link href={n.link_url} className={`${linkClass} font-medium text-foreground`}>
                      My sign-in
                    </Link>
                  </span>
                )
              }
              pending={mark.isPending}
              onRead={onRead(n.mark)}
            />
          ))}
          {unreadProblems.map((p) => (
            <BellRow
              key={p.key}
              read={false}
              dot={dots[p.level]}
              title={
                <Link href={p.link || "/overview?tab=problems"} className={linkClass}>
                  {p.title}
                </Link>
              }
              body={p.detail}
              at={p.mark.since}
              pending={mark.isPending}
              onRead={onRead(p.mark)}
            />
          ))}
        </div>
      )}
    </BellMenu>
  )
}
