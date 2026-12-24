"use client"

import { NotOnThisServer } from "@/components/not-on-this-server"
import { useFeatures } from "@/lib/features"

/**
 * A page or tab of an optional thing, opened by its address on a server that lacks it. While the server's list is not
 * known the page draws as usual.
 */
export function NeedsFeature({ name, children }: { name: string; children: React.ReactNode }) {
  const features = useFeatures()
  if (features && !features.includes(name)) return <NotOnThisServer href="/" home="Machines" />
  return children
}
