import { CaretRightIcon } from "@phosphor-icons/react/dist/ssr"
import { Facts, type Fact } from "@/components/page"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"

/** What only debugging needs, closed until it is asked for. */
export function Details({ rows }: { rows: Fact[] }) {
  return (
    <Collapsible className="group">
      <CollapsibleTrigger className="flex w-fit cursor-pointer items-center gap-1.5 rounded-sm text-sm font-medium outline-none focus-visible:ring-2 focus-visible:ring-ring/30">
        Technical details
        <CaretRightIcon className="size-3.5 text-muted-foreground group-data-open:rotate-90" aria-hidden />
      </CollapsibleTrigger>
      <CollapsibleContent className="pt-3">
        <Facts rows={rows} single />
      </CollapsibleContent>
    </Collapsible>
  )
}
