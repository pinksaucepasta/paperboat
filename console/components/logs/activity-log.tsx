"use client"

import Link from "next/link"
import { useState } from "react"
import { meQuery, useApiQuery, type Data } from "@/lib/api"
import {
  actorName,
  changeLines,
  detailLines,
  eventPhrase,
  reasonText,
  targetHref,
  type ActivityEvent,
} from "@/lib/logs"
import { activityAreas } from "@/lib/logs-params"
import { useTimeFormat } from "@/lib/use-time-format"
import { useCopy, CopyIcons } from "@/components/copy-button"
import { LogsInfo, type LogPlace } from "@/components/logs/logs-page"
import { LogDrawer, LogTable, type LogQuery } from "@/components/logs/log-table"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"

const minute = 60_000

const mono = (text?: string) => text && <span className="font-mono text-code">{text}</span>

/** Activity: who did what, when, to which target, newest first. A row opens its details. */
export function ActivityLog({ place, query }: { place: LogPlace; query: LogQuery<Data<"/v1/activity">> }) {
  const time = useTimeFormat(minute)
  const { data: me } = useApiQuery(meQuery)
  const [open, setOpen] = useState<ActivityEvent>()
  const events = query.data?.pages.flatMap((page) => page.items) ?? []
  const { filters, showMachine } = place
  const filtered = Boolean(
    filters.q ||
    filters.area !== "all" ||
    filters.action ||
    filters.member ||
    filters.denied ||
    filters.range !== "all",
  )
  const info = <LogsInfo days={query.data?.pages[0]?.retention_days} />
  // With one person only what acted for them is said: "API token", "Recipe", "Paperboat".
  const actor = (event: ActivityEvent) => {
    const name = actorName(event, me?.id, place.memberNames)
    return !place.personal
      ? name
      : name === "You"
        ? undefined
        : ({ "You (API token)": "API token", "You (recipe)": "Recipe" }[name] ?? name)
  }
  return (
    <>
      <LogTable
        query={query}
        count={events.length}
        what="activity"
        filtered={filtered}
        empty={{
          info,
          title: "No activity yet",
          description: place.scope.machineId
            ? "What happens on this machine shows up here."
            : "Sign-ins, machines, terminals and changes to the workspace show up here.",
        }}
        columns={[
          { title: "Time", className: "w-36", bar: "w-24", info },
          !place.personal && { title: "Actor", className: "hidden w-[22%] sm:table-cell", bar: "w-28" },
          { title: "Event", bar: "w-48" },
          { title: "Target", className: "hidden w-[18%] md:table-cell", bar: "w-24" },
          showMachine && { title: "Machine", className: "hidden w-[16%] lg:table-cell", bar: "w-20" },
        ]}
      >
        {events.map((event) => {
          const href = targetHref(event.target)
          return (
            <tr key={event.id} className="relative h-14 hover:bg-surface [&>td]:px-3" data-log-row={event.id}>
              <td className="whitespace-nowrap text-muted-foreground tabular-nums">
                <time dateTime={event.occurred_at} title={time.dateTime(event.occurred_at)}>
                  {time.relative(event.occurred_at)}
                </time>
              </td>
              {!place.personal && <td className="hidden truncate sm:table-cell">{actor(event)}</td>}
              <td className="truncate">
                {/* The whole row opens the details; links in other cells sit above this button. */}
                <button
                  type="button"
                  className="text-left after:absolute after:inset-0"
                  aria-label={[eventPhrase(event), actor(event), event.target?.name, time.relative(event.occurred_at)]
                    .filter(Boolean)
                    .join(", ")}
                  onClick={() => setOpen(event)}
                >
                  {eventPhrase(event)}
                </button>
                {place.personal && actor(event) && <span className="text-muted-foreground"> · {actor(event)}</span>}
                {event.result === "denied" && (
                  <>
                    <Badge variant="destructive" className="ml-2 font-normal">
                      Denied
                    </Badge>
                    {event.reason && <span className="ml-2 text-muted-foreground">{reasonText(event.reason)}</span>}
                  </>
                )}
              </td>
              <td className="hidden truncate md:table-cell">
                {event.target?.name &&
                  (href ? (
                    <Link href={href} className="relative z-10 underline-offset-4 hover:underline">
                      {event.target.name}
                    </Link>
                  ) : (
                    event.target.name
                  ))}
              </td>
              {showMachine && (
                <td className="hidden truncate text-muted-foreground lg:table-cell">
                  {event.machine && (
                    <Link
                      href={`/machines/${encodeURIComponent(event.machine.id)}/logs`}
                      className="relative z-10 underline-offset-4 hover:text-foreground hover:underline"
                    >
                      {event.machine.name}
                    </Link>
                  )}
                </td>
              )}
            </tr>
          )
        })}
      </LogTable>
      {open && <EventDrawer event={open} actor={actor(open)} place={place} onClose={() => setOpen(undefined)} />}
    </>
  )
}

function EventDrawer({
  event,
  actor,
  place,
  onClose,
}: {
  event: ActivityEvent
  /** Undefined for yourself in the personal workspace. */
  actor?: string
  place: LogPlace
  onClose: () => void
}) {
  const time = useTimeFormat()
  const json = useCopy(JSON.stringify(event, null, 2))
  const exact = time.exact(event.occurred_at)
  const at = Date.parse(event.occurred_at)
  const around = (offset: number) => new Date(at + offset).toISOString()
  const href = targetHref(event.target)
  const done = (next: Parameters<LogPlace["go"]>[0], machine?: string) => {
    place.go(next, machine)
    onClose()
  }
  return (
    <LogDrawer
      open
      onOpenChange={(open) => !open && onClose()}
      rowId={event.id}
      title={eventPhrase(event)}
      fields={[
        ["Time", `${exact.local} (${exact.utc})`],
        ["Actor", actor],
        ["Event", mono(event.action)],
        ["Area", activityAreas[event.area] ?? event.area],
        [
          "Result",
          event.result === "denied" ? `Denied${event.reason ? `: ${reasonText(event.reason)}` : ""}` : "Allowed",
        ],
        ["Reason", event.result !== "denied" && event.reason],
        ...changeLines(event),
        [
          "Target",
          event.target?.name &&
            (href ? (
              <Link href={href} className="underline-offset-4 hover:underline">
                {event.target.name}
              </Link>
            ) : (
              event.target.name
            )),
        ],
        [
          "Also about",
          event.targets
            ?.map((target) => target.name)
            .filter(Boolean)
            .join(", "),
        ],
        ["Machine", event.machine?.name],
        ["IP address", event.ip],
        ["User agent", event.user_agent],
        ["Request ID", mono(event.request_id)],
        ...detailLines(event.details ?? {}).map(([key, value]): [string, React.ReactNode] => [key, mono(value)]),
      ]}
    >
      <Button variant="outline" onClick={json.copy}>
        <CopyIcons copied={json.copied} />
        Copy JSON
      </Button>
      <Button variant="outline" onClick={() => done({ ...place.filters, view: "activity", action: event.action })}>
        Show events like this
      </Button>
      <Button
        variant="outline"
        onClick={() =>
          done(
            {
              ...place.filters,
              view: "network",
              area: "all",
              action: "",
              q: "",
              protocol: "all",
              member: event.actor.kind === "user" ? event.actor.id : place.filters.member,
              range: "custom",
              since: around(-5 * minute),
              until: around(5 * minute),
            },
            event.machine?.id,
          )
        }
      >
        Show connections
      </Button>
    </LogDrawer>
  )
}
