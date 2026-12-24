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

/** Left, top and how far into its twinkle each star starts. */
const stars = [
  ["64%", 50, 0],
  ["72%", 24, -1],
  ["80%", 58, -2],
  ["90%", 34, -1.5],
  ["54%", 82, -0.6],
  ["33%", 86, -2.4],
  ["94%", 76, -0.3],
] as const

/** The overview's second card on a server without billing: thanks and its version over a sea the boat sails on. */
export function PaperboatCard() {
  const version = useApiQuery(serverVersionQuery).data?.version
  const now = useNow(60_000)
  // The server does not know the viewer's hour (`now` is 0 there and while hydrating), so it paints no sky.
  if (!now) return <StripedPanel className="min-h-37.5" />
  const sky = skyAt(new Date(now).getHours())
  return (
    <div className="sky relative min-h-37.5 min-w-0 overflow-hidden rounded-xl px-4 py-3.5 text-white" data-sky={sky} data-paperboat-card>
      <div aria-hidden className="absolute inset-0">
        {sky === "night" && stars.map(([left, top, delay]) => <i key={left} className="sky-star" style={{ left, top, animationDelay: `${delay}s` }} />)}
        <svg className="sky-orb" viewBox={sky === "night" ? "0 0 8 8" : "0 0 6 6"} shapeRendering="crispEdges">
          <path d={sky === "night" ? "M2 0h3v1H4v1H3v3h1v1h3V5h1v2H7v1H2V7H1V6H0V2h1V1h1z" : "M1 0h4v1h1v4h-1v1h-4v-1h-1v-4h1z"} />
        </svg>
        <div className="sky-wave sky-wave-a" />
        <div className="sky-sail">
          {[0, 1].map((boat) => (
            <div key={boat} className="sky-bob">
              <Logo className="block h-9 w-15" />
            </div>
          ))}
        </div>
        <div className="sky-wave sky-wave-d" />
        <div className="sky-wave sky-wave-e" />
      </div>
      <p className="relative font-heading text-base leading-5 font-semibold tracking-tight sm:text-xl sm:leading-6">
        {/* Floated, so the words make room for it on a narrow card. */}
        <span className="float-right mt-0.5 ml-1.5 font-sans text-[11px] leading-4 font-normal tracking-normal opacity-75">{version}</span>
        Thank you for
        <br />
        choosing Paperboat
      </p>
    </div>
  )
}
