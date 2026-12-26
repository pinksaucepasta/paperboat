"use client"

import { useTimeFormat } from "@/lib/use-time-format"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/**
 * A timestamp in the viewer's time zone. Hovering adds what is not already on screen: the UTC
 * time, plus the exact local time when the text is relative ("2 hours ago") or only a day.
 */
export function Time({
  iso,
  relative = false,
  day = false,
  second = false,
  clock = false,
}: {
  iso: string
  relative?: boolean
  day?: boolean
  /** To the second, without its zone, which hovering adds. */
  second?: boolean
  /** Only the time of day, to the second, for lines that follow one another. */
  clock?: boolean
}) {
  const time = useTimeFormat()
  return (
    <Tooltip>
      <TooltipTrigger render={<time dateTime={iso} className="cursor-default whitespace-nowrap" />}>
        {relative
          ? time.relative(iso)
          : clock
            ? time.date(iso, "seconds")
            : day || second
              ? time.date(iso, day ? "date" : "second")
              : time.dateTime(iso)}
      </TooltipTrigger>
      <TooltipContent side="top" className="flex-col items-start gap-0.5">
        {(relative || day || second || clock) && <span>{time.exact(iso).local}</span>}
        <span className={relative || day || second || clock ? "opacity-70" : undefined}>{time.exact(iso).utc}</span>
      </TooltipContent>
    </Tooltip>
  )
}
