"use client"

import { NotOnThisServer } from "@/components/not-on-this-server"
import { Undrawn } from "@/components/part"
import { useFeatures } from "@/lib/features"
import { useLastCount } from "@/lib/last-count"

/**
 * A page or tab of an optional thing, opened by its address on a server that lacks it. While the server's list is not
 * known the page draws as it did the last time, as usual on a first visit.
 */
export function NeedsFeature({ name, children }: { name: string; children: React.ReactNode }) {
  const features = useFeatures()
  const has = useLastCount(`feature:${name}`, features && Number(features.includes(name)))
  if (features ? !features.includes(name) : has === 0)
    return (
      <main className="flex flex-1 flex-col">
        {/* The page it stands for told nobody that it is drawn. */}
        <Undrawn />
        <NotOnThisServer href="/" home="Machines" />
      </main>
    )
  return children
}
