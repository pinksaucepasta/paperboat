"use client"

import { ProhibitIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { useFeatures } from "@/lib/features"

/**
 * A page or tab of an optional thing, opened by its address on a server that lacks it. While the server's list is not
 * known the page draws as usual.
 */
export function NeedsFeature({ name, children }: { name: string; children: React.ReactNode }) {
  const features = useFeatures()
  if (features && !features.includes(name)) return <NotOnThisServer />
  return children
}

export function NotOnThisServer() {
  return (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ProhibitIcon />
        </EmptyMedia>
        <EmptyTitle>This server does not have this</EmptyTitle>
      </EmptyHeader>
      <EmptyContent>
        <Button size="lg" variant="outline" nativeButton={false} render={<Link href="/" />}>
          Go to Machines
        </Button>
      </EmptyContent>
    </Empty>
  )
}
