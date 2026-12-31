"use client"

import Link from "next/link"
import { useState } from "react"
import { meQuery, useApiQuery, type Data } from "@/lib/api"
import {
  actorName,
  changeLines,
  detailLines,
  eventParts,
  eventSentence,
  reasonText,
  targetHref,
  targetLabel,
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
import { useCount } from "@/lib/last-count"

const minute = 60_000

const mono = (text?: string) => text && <span className="font-mono text-code">{text}</span>

/** A long value on one line: hovering shows all of it, a click copies it. */
const oneLine = (text?: string, className?: string) =>
  text && <CopyText value={text} title={text} className={className} />

/** Activity: who did what, when, to which target, newest first. A row opens its details. */
export function ActivityLog({
  place,
  query,
  onReadingChange,
}: {
  place: LogPlace
  query: LogQuery<Data<"/v1/activity">>
  onReadingChange?: (reading: boolean) => void
}) {
  const time = useTimeFormat(minute)
  const { data: me } = useApiQuery(meQuery)
  const [open, setOpen] = useState<ActivityEvent>()
  const openEvent = (event: ActivityEvent | undefined) => {
    setOpen(event)
    onReadingChange?.(Boolean(event))
  }
  const events = query.data?.pages.flatMap((page) => page.items) ?? []
  const { filters, showMachine } = place
  // Agents and account changes are about no machine: then that column stays empty.
  const onMachines = useCount("on-machines", query.data && Number(events.some((event) => event.machine)), 1) === 1
  const filtered = Boolean(
    filters.q ||
    filters.area !== "all" ||
    filters.action ||
    filters.member ||
    filters.denied ||
    filters.range !== "all",
  )
  const info = <LogsInfo days={query.data?.pages[0]?.retention_days} />
  // With one person only what acted for them is said: "API token", "Recipe". What Paperboat did itself is in the details.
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
            className: "w-32 sm:w-36 xl:w-[15%]",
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
            cellClassName: "text-foreground",
            bar: "w-72",
            // One sentence: "Deleted the tunnel web". What it is about gives way first, then the rest is cut.
            cell: (event) => {
              const { phrase, object } = eventParts(event)
              return (
                <span className="flex min-w-0 items-center gap-1.5">
                  {/* The whole row opens the details; links in it sit above this button. */}
                  <button
                    type="button"
                    className="min-w-0 shrink-0 truncate text-left after:absolute after:inset-0 max-sm:shrink"
                    title={phrase}
                    aria-label={[eventSentence(event), actor(event), time.relative(event.occurred_at)]
                      .filter(Boolean)
                      .join(", ")}
                    onClick={() => openEvent(event)}
                  >
                    {phrase}
                  </button>
                  {object?.lead && <span className="shrink-0">{object.lead}</span>}
                  {object &&
                    (object.named ? (
                      <Target target={event.target} />
                    ) : (
                      <span className="min-w-0 truncate">{object.name}</span>
                    ))}
                  {place.personal && actor(event) && actor(event) !== "Paperboat" && (
                    <span className="shrink-0 text-muted-foreground max-sm:hidden">by {actor(event)}</span>
                  )}
                  {event.result === "denied" && (
                    <>
                      <Badge variant="destructive" className="font-normal">
                        Denied
                      </Badge>
                      {event.reason && (
                        <span
                          className="min-w-0 truncate text-muted-foreground max-sm:hidden"
                          title={reasonText(event.reason)}
                        >
                          {reasonText(event.reason)}
                        </span>
                      )}
                    </>
                  )}
                </span>
              )
            },
          },
          showMachine && {
            header: "Machine",
            className: "hidden w-[16%] lg:table-cell",
            bar: "w-20",
            empty: !onMachines,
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
      {open && <EventDrawer event={open} actor={actor(open)} place={place} onClose={() => openEvent(undefined)} />}
    </>
  )
}

/** What an event is about, as the end of its sentence. */
function Target({ target }: { target: ActivityEvent["target"] }) {
  const label = targetLabel(target)
  if (!label) return null
  const href = targetHref(target)
  const name = "min-w-0 truncate font-medium"
  return href ? (
    <Link href={href} title={label} className={`relative z-10 underline-offset-4 hover:underline ${name}`}>
      {label}
    </Link>
  ) : (
    <span title={label} className={name}>
      {label}
    </span>
  )
}

function TargetLink({ target }: { target: ActivityEvent["target"] }) {
  const label = targetLabel(target, true)
  if (!label) return null
  const href = targetHref(target)
  return href ? (
    <Link href={href} className="underline-offset-4 hover:underline">
      {label}
    </Link>
  ) : (
    label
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
  const done = (next: Parameters<LogPlace["go"]>[0], machine?: string) => {
    place.go(next, machine)
    onClose()
  }
  const also =
    event.targets?.filter(
      (target) =>
        targetLabel(target) && (!event.machine || target.kind !== "machine" || target.id !== event.machine.id),
    ) ?? []
  return (
    <LogDrawer
      open
      onOpenChange={(open) => !open && onClose()}
      rowId={event.id}
      title={eventSentence(event)}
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
        ...changeLines(event).map(([label, value]): [string, React.ReactNode] => [
          label,
          <span key={label} data-sentence className="wrap-anywhere whitespace-normal">
            {value}
          </span>,
        ]),
        ["Target", targetLabel(event.target) && <TargetLink key="target" target={event.target} />],
        [
          "Also about",
          also.length > 0 &&
            also.map((target, index) => (
              <span key={`${target.kind}:${target.id}`}>
                {index > 0 && ", "}
                <TargetLink target={target} />
              </span>
            )),
        ],
        ["Machine", event.machine?.name],
        ["IP address", event.ip],
        ["User agent", oneLine(event.user_agent)],
        ["Request ID", oneLine(event.request_id, "font-mono text-code")],
        ...detailLines(event).map(([key, value]): [string, React.ReactNode] => [key, mono(value)]),
      ]}
    >
      <Button
        variant="outline"
        onClick={() => done({ ...place.filters, view: "activity", action: event.action, connection: "" })}
      >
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
              connection: "",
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
