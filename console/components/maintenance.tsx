"use client"

import { useQueryClient } from "@tanstack/react-query"
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react"
import { BrandScreen, brandPrimary } from "@/components/brand-screen"
import { Button } from "@/components/button"
import { expectedBack, underMaintenance } from "@/lib/maintenance-text"
import {
  askNow,
  askOnReturn,
  maintenance,
  maintenanceOver,
  startMaintenance,
  watchMaintenance,
  type Maintenance,
} from "@/lib/maintenance"
import { useHydrated } from "@/lib/use-hydrated"
import { useNow } from "@/lib/use-now"

/** Covers the page while the server is in maintenance. The page stays mounted below, so what was typed is there afterwards. */
export function MaintenanceCover() {
  const now = useSyncExternalStore(watchMaintenance, maintenance, () => undefined)
  return now ? <Cover maintenance={now} /> : null
}

const events = ["pointerdown", "mousedown", "touchstart", "click", "keydown", "focusin", "focusout"] as const

function Cover({ maintenance }: { maintenance: Maintenance }) {
  const client = useQueryClient()
  const dialog = useRef<HTMLDialogElement>(null)
  const [asking, setAsking] = useState(false)

  useLayoutEffect(() => {
    const cover = dialog.current!
    // An open dialog, menu or popover of the page closes on Escape, on a press outside it and when it loses the focus,
    // and what was typed in it would be lost: nothing pressed here reaches the page, so the button is handled here too.
    const guard = (event: Event) => {
      event.stopPropagation()
      if (event instanceof KeyboardEvent && event.key === "Escape") event.preventDefault()
      if (event.type !== "click" || !(event.target as Element).closest("[data-try-again]")) return
      setAsking(true)
      void askNow().finally(() => setAsking(false))
    }
    const back = () => document.visibilityState === "visible" && askOnReturn()
    for (const type of events) window.addEventListener(type, guard, true)
    window.addEventListener("focus", back)
    document.addEventListener("visibilitychange", back)
    cover.showModal()
    return () => {
      cover.close() // gives the focus back to where it was
      for (const type of events) window.removeEventListener(type, guard, true)
      window.removeEventListener("focus", back)
      document.removeEventListener("visibilitychange", back)
    }
  }, [])
  // Reads that waited go on by themselves; one that gave up meanwhile is asked again.
  useEffect(
    () => () => void client.refetchQueries({ type: "active", predicate: (query) => query.state.status === "error" }),
    [client],
  )

  return (
    <dialog
      ref={dialog}
      aria-labelledby="maintenance-title"
      data-maintenance
      className="m-0 size-full max-h-none max-w-none overflow-y-auto border-0 p-0"
      // A phone's back gesture can close any dialog.
      onClose={(event) => event.currentTarget.isConnected && event.currentTarget.showModal()}
    >
      <Notice maintenance={maintenance} asking={asking} />
    </dialog>
  )
}

function Notice({ maintenance, asking }: { maintenance: Maintenance; asking?: boolean }) {
  const now = useNow()
  const back = now ? expectedBack(maintenance.expectedEnd, now) : undefined
  return (
    <BrandScreen home={false}>
      <div className="flex flex-col items-center gap-3 text-center">
        <h1
          id="maintenance-title"
          className="font-heading text-[clamp(1.75rem,4vw,2.5rem)] leading-[1.1] font-semibold tracking-[-0.03em] text-balance"
        >
          {underMaintenance}
        </h1>
        {back && <p className="text-base text-balance text-white/75">{back}</p>}
        {maintenance.text && (
          <p className="text-base text-balance wrap-anywhere text-white/75" data-sentence>
            {maintenance.text}
          </p>
        )}
        <Button data-try-again size="lg" className={`mt-3 ${brandPrimary}`} aria-disabled={asking}>
          {asking ? "Retrying…" : "Retry"}
        </Button>
      </div>
    </BrandScreen>
  )
}

/** Maintenance the server found while it made the page: covers it from the first HTML on, then hands over to MaintenanceCover. */
export function MaintenanceFound({ maintenance, next }: { maintenance: Maintenance; next?: string }) {
  const hydrated = useHydrated()
  // Before the page's own reads start (they do in effects), so none of them is sent only to be refused.
  useLayoutEffect(() => startMaintenance(maintenance), [maintenance])
  useEffect(() => {
    if (!next) return
    const left = new AbortController()
    maintenanceOver(left.signal).then(
      () => window.location.assign(next),
      () => undefined,
    )
    return () => left.abort()
  }, [next])
  return hydrated ? null : (
    <div className="fixed inset-0 z-50 overflow-y-auto">
      <Notice maintenance={maintenance} />
    </div>
  )
}
