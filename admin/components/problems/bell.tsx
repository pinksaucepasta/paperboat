"use client"

import Link from "next/link"
import { BellEmpty, BellMenu } from "@/components/bell-menu"
import { LevelDot } from "@/components/problems/level-dot"
import { Time } from "@/components/time"
import { useCan } from "@/lib/api"
import { useOpenProblems } from "@/lib/problems"

/** The header's bell: what is wrong now, on every page. */
export function ProblemsBell() {
  const operate = useCan("operate")
  const { open, query } = useOpenProblems()
  if (!operate) return null
  return (
    <BellMenu label="Problems" total={open?.length ?? 0} waiting="open">
      {!open?.length ? (
        <BellEmpty>
          {open ? "Nothing is wrong right now" : query.isError ? "Couldn’t load the problems" : "Loading…"}
        </BellEmpty>
      ) : (
        <ul className="flex flex-col">
          {open.map((p) => (
            <li key={p.key} className="flex gap-3 border-b border-divider py-3 last:border-b-0">
              <LevelDot tone={p.level} />
              <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                <Link
                  href={p.link || "/overview?tab=problems"}
                  className="rounded-sm font-medium wrap-anywhere outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"
                >
                  {p.title}
                </Link>
                {p.detail && <span className="wrap-anywhere text-muted-foreground">{p.detail}</span>}
                <span className="text-xs text-muted-foreground">
                  <Time iso={new Date(p.since).toISOString()} relative />
                </span>
              </span>
            </li>
          ))}
        </ul>
      )}
    </BellMenu>
  )
}
