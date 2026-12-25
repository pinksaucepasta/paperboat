"use client"

import { cn } from "cn"
import { useRef, useState } from "react"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/** A tooltip over a dot or a cut text that also opens on focus and, as a tooltip alone does not, on a tap. */
export function HoverTip({
  label,
  trigger = <button type="button" />,
  className,
  content,
  children = label,
}: {
  label: string
  trigger?: React.ReactElement
  className?: string
  /** What is hovered. */
  content: React.ReactNode
  /** The tooltip, when it says more than the word. */
  children?: React.ReactNode
}) {
  const [open, setOpen] = useState(false)
  // A finger does not hover: what a tap opened stays until a tap elsewhere, not until the layout moves under it.
  const touched = useRef(false)
  return (
    <Tooltip
      open={open}
      onOpenChange={(next, details) =>
        !next && touched.current && details.reason === "trigger-hover" ? details.cancel() : setOpen(next)
      }
    >
      <TooltipTrigger
        render={trigger}
        closeOnClick={false}
        onPointerDown={(e) => (touched.current = e.pointerType === "touch")}
        onClick={() => setOpen(true)}
        aria-label={label}
        className={cn(
          "relative z-10 -m-1.5 inline-flex rounded-sm p-1.5 outline-none focus-visible:ring-2 focus-visible:ring-ring/30",
          className,
        )}
      >
        {content}
      </TooltipTrigger>
      <TooltipContent side="top" className="flex-col items-start gap-0.5">
        {children}
      </TooltipContent>
    </Tooltip>
  )
}
