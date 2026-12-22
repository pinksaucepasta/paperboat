import { cn } from "@/lib/utils"

/** A `surface-pattern` panel whose content may reach past its edge (a chart's readout): only the stripes are clipped. */
export function StripedPanel({ className, children, ...props }: React.ComponentProps<"div">) {
  return (
    <div className={cn("relative isolate", className)} {...props}>
      {children}
      <span aria-hidden className="absolute! surface-pattern inset-0 -z-10" />
    </div>
  )
}
