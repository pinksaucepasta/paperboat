"use client"

import { queryOptions } from "@tanstack/react-query"
import { useEffect, useId, useRef, useState } from "react"
import { api, useApiQuery } from "@/lib/api"
import { useNow } from "@/lib/use-now"
import { Logo } from "@/components/logo"
import { StripedPanel } from "@/components/striped-panel"
import { clamp, hourOf, litMoon, moonPhase, skyAt } from "@/lib/sky"

const serverVersionQuery = queryOptions({
  queryKey: ["server-version"],
  queryFn: ({ signal }) => api<{ version: string }>("server-version", { signal }),
})

const between = (a: number, b: number) => a + Math.random() * (b - a)

/** Where the words end on a card with room beside them: the sun, the moon and the birds stay right of it. */
const wordsEnd = 214

const wings =
  '<svg viewBox="0 0 24 12"><g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><path d="M12 7Q7 1 1 4"/><path d="M12 7Q17 1 23 4"/></g></svg>'

/** One flight: how many birds, how high, which way, how fast and how each flaps is new every time. */
function fly(layer: HTMLDivElement) {
  const width = layer.clientWidth
  const hour = hourOf()
  // By day, and only on a card with room right of the words.
  if (hour <= 5.5 || hour >= 18.8 || width < wordsEnd + 30) return
  const right = Math.random() < 0.5
  const count = Math.random() < 0.3 ? 1 : Math.round(between(2, 6))
  const from = between(26, 74)
  const climb = between(-26, 18)
  const duration = (between(15, 30) * 1000 * width) / 350
  const size = between(8, 13)
  for (let i = 0; i < count; i++) {
    const wide = size * between(0.82, 1.12)
    const row = Math.ceil(i / 2)
    const bird = document.createElement("div")
    bird.className = "sky-bird"
    bird.style.width = `${wide}px`
    bird.innerHTML = wings
    layer.append(bird)
    const dx = (right ? -1 : 1) * (row * wide * 1.25 + between(-3, 3))
    const dy = (i % 2 ? 1 : -1) * row * wide * 0.55 + between(-3, 3)
    const path = Array.from({ length: 10 }, (_, k) => {
      const p = k / 9
      const x = right ? -30 + (width + 60) * p : width + 30 - (width + 60) * p
      // Seen only past the words.
      const past = clamp((x - wordsEnd) / 24)
      return {
        transform: `translate3d(${x + dx}px,${from + dy + climb * p + between(-3, 3)}px,0)`,
        opacity: 0.85 * past,
        easing: "linear",
      }
    })
    bird.animate(path, { duration: duration * between(0.97, 1.05), fill: "both" }).finished.then(
      () => bird.remove(),
      () => {},
    )
    // A few beats, then a glide.
    const beats = Array.from({ length: Math.floor(between(3, 5)) }, () => [1, -0.35]).flat()
    const flap = bird.firstElementChild as SVGElement
    flap.style.transformOrigin = "50% 58%"
    flap.animate(
      [...beats, 0.8, 0.7, 0.85, 1].map((y) => ({ transform: `scaleY(${y})`, easing: "ease-in-out" })),
      { duration: between(2400, 4200), iterations: Infinity, delay: -between(0, 4000) },
    )
  }
}

/** Flights now and then while the page is looked at; none with reduced motion. */
function useFlights() {
  const layer = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const sky = layer.current
    if (!sky || matchMedia("(prefers-reduced-motion: reduce)").matches) return
    let timer: number | undefined
    const later = (ms: number) => {
      timer = window.setTimeout(() => {
        fly(sky)
        later(between(12_000, 50_000))
      }, ms)
    }
    const watch = () => {
      window.clearTimeout(timer)
      if (document.hidden) sky.replaceChildren()
      else later(600)
    }
    watch()
    document.addEventListener("visibilitychange", watch)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener("visibilitychange", watch)
      sky.replaceChildren()
    }
  }, [])
  return layer
}

const newStar = () => {
  const size = Math.random() < 0.18 ? 2 : between(0.8, 1.5)
  const high = between(0.35, 0.95)
  return {
    left: `${between(1, 99)}%`,
    top: `${between(3, 72)}%`,
    width: size,
    height: size,
    "--hi": high,
    "--lo": high * between(0.25, 0.8),
    animationDuration: `${between(2.5, 8)}s`,
    animationDelay: `-${between(0, 8)}s`,
  } as React.CSSProperties
}

function Moon({ phase }: { phase: number }) {
  const id = useId()
  return (
    <>
      <defs>
        <radialGradient id={`${id}g`} cx=".42" cy=".38" r=".68">
          <stop offset=".5" stopColor="#f5f0dd" />
          <stop offset="1" stopColor="#cfc8b2" />
        </radialGradient>
        <clipPath id={`${id}c`}>
          <path d={litMoon(phase)} />
        </clipPath>
      </defs>
      {/* The part in shadow stays visible, so that the moon is round on every day. */}
      <circle cx="16" cy="16" r="15" fill="#cfc8b2" opacity=".4" />
      <g clipPath={`url(#${id}c)`}>
        <circle cx="16" cy="16" r="15" fill={`url(#${id}g)`} />
        <g fill="#b9b39f" opacity=".55">
          <ellipse cx="11.5" cy="10" rx="4.6" ry="3.9" />
          <ellipse cx="18.6" cy="9" rx="2.7" ry="2.3" />
          <ellipse cx="22.4" cy="13" rx="2.2" ry="2.7" />
          <path d="M6 14c3-1 5 1 5.5 4s-1 5-3 4.5S4.5 16 6 14Z" />
          <ellipse cx="24.6" cy="9.2" rx="1.2" ry="1.5" />
        </g>
        <g fill="#fffdf2" opacity=".75">
          <circle cx="16.8" cy="25.2" r="1.2" />
          <circle cx="12.3" cy="16.8" r=".8" />
          <circle cx="20.5" cy="20" r=".6" />
        </g>
        <path
          d="M16.8 25.2L13 20M16.8 25.2L21 21.5M16.8 25.2L16 29.5"
          stroke="#fffdf2"
          strokeWidth=".35"
          opacity=".5"
        />
      </g>
    </>
  )
}

function Sea({ at, version }: { at: Date; version: string | undefined }) {
  const [stars] = useState(() => Array.from({ length: 34 }, newStar))
  const birds = useFlights()
  const sky = skyAt(hourOf(at))
  const colours = { "--t": sky.top, "--b": sky.bottom, "--d": sky.front, "--wa": sky.back } as React.CSSProperties
  // Across the part right of the words; a narrower card draws neither sun nor moon.
  const place = (body: { t: number; y: number }) =>
    `translate3d(calc(${wordsEnd + 18}px + (100cqw - ${wordsEnd + 38}px) * ${body.t}),${body.y}px,0)`
  return (
    <div
      className="sky relative min-h-37.5 min-w-0 overflow-hidden rounded-xl text-white"
      style={colours}
      data-paperboat-card
    >
      <div aria-hidden>
        <div className="absolute inset-0" style={{ opacity: sky.stars }}>
          {stars.map((star, i) => (
            <i key={i} className="sky-star" style={star} />
          ))}
        </div>
        <div
          className="sky-body sky-sun @max-[260px]:hidden"
          data-sky-sun
          style={
            {
              transform: place(sky.sun),
              visibility: sky.sun.up ? "visible" : "hidden",
              "--s1": sky.sun.core,
              "--s2": sky.sun.rim,
            } as React.CSSProperties
          }
        />
        <svg
          className="sky-body sky-moon @max-[260px]:hidden"
          viewBox="0 0 32 32"
          style={{ transform: place(sky.moon), opacity: sky.moon.opacity }}
          data-sky-moon
        >
          <Moon phase={moonPhase(at)} />
        </svg>
        <div ref={birds} className="pointer-events-none absolute inset-0" />
      </div>
      <div className="relative p-3 @min-[260px]:p-4" data-sky-words>
        {/* Three lines on a narrow card and two on a wide one, so that the words stay large and clear of the boat. */}
        <p className="text-[length:min(1.25rem,calc((100cqw-1.5rem)/6))] leading-[1.15] font-semibold tracking-tight whitespace-nowrap">
          Thank you <br className="@min-[260px]:hidden" />
          for <br className="@max-[260px]:hidden" />
          choosing <br className="@min-[260px]:hidden" />
          Paperboat
        </p>
        <p className="mt-1.5 h-4.5 truncate text-xs opacity-75">{version && `Version ${version}`}</p>
      </div>
      <div aria-hidden>
        <div className="sky-wave sky-wave-a" />
        <div className="sky-sail" data-sky-sail>
          <Logo className="absolute top-0 left-0 h-6 w-10" />
          <Logo className="absolute top-0 left-0 h-6 w-10" />
        </div>
        <div className="sky-wave sky-wave-d" />
      </div>
    </div>
  )
}

/** The overview's second card on a server without billing: thanks and its version over a sea the boat sails on. */
export function PaperboatCard() {
  const version = useApiQuery(serverVersionQuery).data?.version
  const now = useNow(60_000)
  // The server does not know the viewer's clock (`now` is 0 there and while hydrating), so it paints no sky.
  if (!now) return <StripedPanel className="min-h-37.5" />
  return <Sea at={new Date(now)} version={version} />
}
