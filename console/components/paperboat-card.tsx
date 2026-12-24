"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, useApiQuery } from "@/lib/api"
import { skyAt } from "@/lib/sky"
import { useNow } from "@/lib/use-now"
import { Logo } from "@/components/logo"
import { StripedPanel } from "@/components/striped-panel"

const serverVersionQuery = queryOptions({
  queryKey: ["server-version"],
  queryFn: ({ signal }) => api<{ version: string }>("server-version", { signal }),
})

/** Left and top in percent, size in px, how far into its fade each star starts. */
const stars = [
  [58, 12, 2, 0],
  [66, 34, 1.5, -2],
  [72, 14, 1.5, -4],
  [80, 46, 2, -1],
  [93, 40, 1.5, -3],
  [63, 54, 1.5, -5],
  [95, 12, 2, -2.5],
  [52, 30, 1.5, -3.5],
  [47, 58, 1.5, -1.5],
  [88, 58, 1.5, -4.5],
]

/** Left, top and width in px, how far into its wingbeat each bird starts. */
const birds = [
  [0, 10, 13, 0],
  [20, 2, 11, -0.5],
  [26, 20, 10, -1.1],
]

/** The overview's second card on a server without billing: thanks and its version over a sea the boat sails on. */
export function PaperboatCard() {
  const version = useApiQuery(serverVersionQuery).data?.version
  const now = useNow(60_000)
  // The server does not know the viewer's hour (`now` is 0 there and while hydrating), so it paints no sky.
  if (!now) return <StripedPanel className="min-h-37.5" />
  const sky = skyAt(new Date(now).getHours())
  return (
    <div className="sky relative min-h-37.5 min-w-0 overflow-hidden rounded-xl p-4 text-white" data-sky={sky} data-paperboat-card>
      <div aria-hidden>
        {sky === "night" ? (
          <>
            {stars.map(([left, top, size, delay]) => (
              <i key={left} className="sky-star" style={{ left: `${left}%`, top: `${top}%`, width: size, height: size, animationDelay: `${delay}s` }} />
            ))}
            <svg className="sky-moon" viewBox="0 0 24 24">
              <path d="M15 2a10 10 0 1 0 7 13.5A8.5 8.5 0 0 1 15 2Z" />
            </svg>
          </>
        ) : (
          <>
            <div className="sky-sun" />
            <div className="sky-flock">
              {birds.map(([left, top, width, delay]) => (
                <svg key={left} className="sky-bird" style={{ left, top, width, animationDelay: `${delay}s` }} viewBox="0 0 24 10">
                  <path d="M1 3Q7 0 12 8Q17 0 23 3" fill="none" stroke="currentColor" strokeWidth={2} strokeLinecap="round" strokeLinejoin="round" />
                </svg>
              ))}
            </div>
          </>
        )}
      </div>
      <p className="relative text-xl leading-6 font-semibold tracking-tight">
        Thank you for
        <br />
        choosing Paperboat
      </p>
      <p className="relative mt-1.5 h-4.5 truncate text-xs opacity-75">{version && `Version ${version}`}</p>
      <div aria-hidden>
        <div className="sky-wave sky-wave-a" />
        <div className="sky-sail">
          <Logo className="absolute top-0 left-0 h-6 w-10" />
          <Logo className="absolute top-0 left-0 h-6 w-10" />
        </div>
        <div className="sky-wave sky-wave-d" />
      </div>
    </div>
  )
}
