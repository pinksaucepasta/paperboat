import { ProhibitIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"

/** A page of an optional thing, opened by its address on a server that lacks it. */
export function NotOnThisServer({ href, home }: { href: string; home: string }) {
  return (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ProhibitIcon />
        </EmptyMedia>
        <EmptyTitle>This server does not have this</EmptyTitle>
      </EmptyHeader>
      <EmptyContent>
        <Button size="lg" variant="outline" nativeButton={false} render={<Link href={href} />}>
          Go to {home}
        </Button>
      </EmptyContent>
    </Empty>
  )
}
