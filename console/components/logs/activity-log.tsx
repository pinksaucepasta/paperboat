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
import { CopyText } from "@/components/copy-button"
import { LogsInfo, type LogPlace } from "@/components/logs/logs-page"
import { LogDrawer, LogTable, type LogQuery } from "@/components/logs/log-table"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { Time } from "@/components/time"

const minute = 60_000

const mono = (text?: string) => text && <span className="font-mono text-code">{text}</span>

/** A long value on one line: hovering shows all of it, a click copies it. */
const oneLine = (text?: string, className?: string) =>
  text && <CopyText value={text} title={text} className={className} />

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
        : event.actor.kind === "agent"
          ? undefined // the event names it
          : ({ "You (API token)": "API token", "You (recipe)": "Recipe" }[name] ?? name)
  }
  return (
    <>
      <LogTable
        query={query}
        items={events}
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
          {
            header: "Time",
            className: "w-28 sm:w-36",
            cellClassName: "whitespace-nowrap text-muted-foreground tabular-nums",
            bar: "w-24",
            info,
            cell: (event) => (
              <time dateTime={event.occurred_at} title={time.dateTime(event.occurred_at)}>
                {time.relative(event.occurred_at)}
              </time>
            ),
          },
          !place.personal && {
            header: "Actor",
            className: "hidden w-[22%] sm:table-cell",
            cellClassName: "text-foreground",
            bar: "w-28",
            cell: actor,
          },
          {
            header: "Event",
            // On a phone the whole event, over as many lines as it needs.
            cellClassName: "py-2 text-foreground whitespace-normal wrap-anywhere sm:py-0 sm:truncate",
            bar: "w-48",
            cell: (event) => (
              <>
                {/* The whole row opens the details; links in other cells sit above this button. */}
                <button
                  type="button"
                  className="mr-2 text-left after:absolute after:inset-0"
                  aria-label={[eventPhrase(event), actor(event), event.target?.name, time.relative(event.occurred_at)]
                    .filter(Boolean)
                    .join(", ")}
                  onClick={() => setOpen(event)}
                >
                  {eventPhrase(event)}
                </button>
                {place.personal && actor(event) && <span className="mr-2 text-muted-foreground">· {actor(event)}</span>}
                {event.result === "denied" && (
                  <>
                    <Badge variant="destructive" className="mr-2 font-normal">
                      Denied
                    </Badge>
                    {event.reason && <span className="text-muted-foreground">{reasonText(event.reason)}</span>}
                  </>
                )}
              </>
            ),
          },
          {
            header: "Target",
            className: "hidden w-[18%] md:table-cell",
            cellClassName: "text-foreground",
            bar: "w-24",
            cell: ({ target }) => {
              const href = targetHref(target)
              return target?.name && href ? (
                <Link href={href} className="relative z-10 underline-offset-4 hover:underline">
                  {target.name}
                </Link>
              ) : (
                target?.name
              )
            },
          },
          showMachine && {
            header: "Machine",
            className: "hidden w-[16%] lg:table-cell",
            bar: "w-20",
            cell: ({ machine }) =>
              machine && (
                <Link
                  href={`/machines/${encodeURIComponent(machine.id)}/logs`}
                  className="relative z-10 underline-offset-4 hover:text-foreground hover:underline"
                >
                  {machine.name}
                </Link>
              ),
          },
        ]}
      />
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
      json={event}
      fields={[
        ["Time", <Time key="time" iso={event.occurred_at} second />],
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
        ["User agent", oneLine(event.user_agent)],
        ["Request ID", oneLine(event.request_id, "font-mono text-code")],
        ...detailLines(event).map(([key, value]): [string, React.ReactNode] => [key, mono(value)]),
      ]}
    >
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
