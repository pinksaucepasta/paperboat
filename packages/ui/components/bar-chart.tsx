"use client"

import { Tooltip as TooltipPrimitive } from "@base-ui/react/tooltip"
import { useState } from "react"
import { Skeleton } from "@/components/ui/skeleton"
import { Tooltip } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"

/** One bar: `text` is its value as read out, `parts` what it is stacked from, bottom first. */
export type Bar = {
  key: string
  label: string
  value: number
  text: string
  parts?: { key: string; label: string; fill: string; value: number; text: string }[]
}

// The sticky page header covers this much of the window's top.
const headerHeight = () => {
  const root = getComputedStyle(document.documentElement)
  return parseFloat(root.getPropertyValue("--header-height")) * parseFloat(root.fontSize)
}

/**
 * A number per hour, day or week as bars (stacked when they have parts); a bar's height is its value. Pointing at, touching
 * or stepping to a bar with the arrow keys reads out its exact values.
 */
export function BarChart({ title, bars, className }: { title: string; bars: Bar[]; className: string }) {
  const [active, setActive] = useState<number>()
  const [slider, setSlider] = useState<HTMLDivElement | null>(null)
  const last = bars.length - 1
  const peak = Math.max(1, ...bars.map((bar) => bar.value))
  const at = active === undefined ? undefined : bars[Math.min(active, last)]
  const point = (event: React.PointerEvent<HTMLDivElement>) => {
    const box = event.currentTarget.getBoundingClientRect()
    const index = Math.floor(((event.clientX - box.left) / box.width) * bars.length)
    setActive(Math.max(0, Math.min(last, index)))
  }
  const step = (event: React.KeyboardEvent) => {
    const from = active ?? last
    const to = { ArrowLeft: from - 1, ArrowRight: from + 1, Home: 0, End: last }[event.key]
    if (to !== undefined) {
      event.preventDefault()
      setActive(Math.max(0, Math.min(last, to)))
    } else if (event.key === "Escape") setActive(undefined)
  }
  if (last < 0) return <BarChartFrame className={className} />
  const shown = bars[Math.min(active ?? last, last)]

  return (
    <BarChartFrame className={className} from={bars[0].label} to={last > 0 ? bars[last].label : undefined}>
      <div
        ref={setSlider}
        role="slider"
        aria-label={title}
        aria-valuemin={0}
        aria-valuemax={last}
        aria-valuenow={active ?? last}
        aria-valuetext={[
          `${shown.label}: ${shown.text}`,
          ...(shown.parts ?? []).map((part) => `${part.label} ${part.text}`),
        ].join(", ")}
        tabIndex={0}
        className="absolute inset-0 flex touch-pan-y rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
        onPointerMove={point}
        onPointerDown={point}
        onPointerLeave={(event) => event.pointerType === "mouse" && setActive(undefined)}
        onKeyDown={step}
        onBlur={() => setActive(undefined)}
      >
        {bars.map((bar) => (
          <div
            key={bar.key}
            className={cn(
              "flex min-w-0 flex-1 items-end justify-center px-[min(1.5px,10%)] transition-opacity",
              at && bar !== at && "opacity-40",
            )}
          >
            <div
              className="flex w-full max-w-6 flex-col-reverse gap-px overflow-hidden rounded-t-[3px]"
              style={{ height: `${(bar.value / peak) * 100}%`, minHeight: bar.value ? 2 : 0 }}
            >
              {bar.parts ? (
                bar.parts.map(
                  (part) =>
                    part.value > 0 && (
                      <span key={part.key} className={cn("basis-0", part.fill)} style={{ flexGrow: part.value }} />
                    ),
                )
              ) : (
                <span className="grow bg-primary/70" />
              )}
            </div>
          </div>
        ))}
      </div>
      {/* Above its bar, or below when the header leaves no room, and never past the window's sides. */}
      {at && active !== undefined && (
        <Tooltip open>
          <TooltipPrimitive.Portal>
            <TooltipPrimitive.Positioner
              anchor={slider?.children[Math.min(active, last)]}
              side="top"
              sideOffset={6}
              collisionPadding={{ top: headerHeight() + 4, right: 8, bottom: 8, left: 8 }}
              className="pointer-events-none isolate z-50"
            >
              <TooltipPrimitive.Popup
                className="flex w-36 flex-col gap-1 rounded-md bg-popover p-2.5 text-xs text-popover-foreground shadow-md ring-1 ring-foreground/10"
                data-bar-readout
              >
                <span className="flex justify-between gap-3">
                  <span className="text-muted-foreground">{at.label}</span>
                  <span className="font-medium">{at.text}</span>
                </span>
                {at.parts?.map((part) => (
                  <span key={part.key} className="flex items-center justify-between gap-3">
                    <BarPart label={part.label} fill={part.fill} />
                    <span>{part.text}</span>
                  </span>
                ))}
              </TooltipPrimitive.Popup>
            </TooltipPrimitive.Positioner>
          </TooltipPrimitive.Portal>
        </Tooltip>
      )}
    </BarChartFrame>
  )
}

/** The chart's box: its baseline and the line of dates under it, which are placeholders while loading (`from` absent). */
export function BarChartFrame({
  className,
  from,
  to,
  children,
}: {
  className: string
  from?: React.ReactNode
  to?: React.ReactNode
  children?: React.ReactNode
}) {
  return (
    <div className="flex flex-col gap-2">
      <div className={cn("relative border-b border-foreground/10", className)}>{children}</div>
      <div className="flex h-4 items-center justify-between text-xs text-muted-foreground">
        {from ? <span>{from}</span> : <Skeleton className="h-2.5 w-9 bg-foreground/10" />}
        {from ? <span>{to}</span> : <Skeleton className="h-2.5 w-9 bg-foreground/10" />}
      </div>
    </div>
  )
}

/** What a colour of the chart stands for. */
export function BarPart({ label, fill }: { label: string; fill: string }) {
  return (
    <span className="flex items-center gap-1.5 whitespace-nowrap text-muted-foreground">
      <span className={cn("size-2 shrink-0 rounded-[2px]", fill)} />
      <span className="trim-cap">{label}</span>
    </span>
  )
}
