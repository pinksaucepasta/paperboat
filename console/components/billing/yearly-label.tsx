import { KeptWidth } from "@/components/kept"
import { useCount } from "@/lib/last-count"

/** The yearly option of a price toggle, with what it saves (`off`, in percent: 0 for nothing, undefined while loading). */
export function YearlyLabel({ off }: { off?: number }) {
  const saves = useCount("saves", off && 1, 1) > 0
  return (
    <>
      Yearly
      {saves && (
        <KeptWidth name="saves" className="h-3 w-12">
          {off && <span className="text-success">{off}% off</span>}
        </KeptWidth>
      )}
    </>
  )
}
