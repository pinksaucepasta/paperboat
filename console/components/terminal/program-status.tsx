import { HoverTip } from "@/components/hover-tip"
import { SentenceSkeleton } from "@/components/skeletons"
import { Skeleton } from "@/components/ui/skeleton"
import { StatusDot } from "@/components/status-dot"
import { statusWords, type ProgramStatus, type TabLook } from "@/lib/terminal/details"

/** The dot of what a terminal's program says about its work: amber asks for you, blue is finished and not looked at yet. */
export function ProgramDot({ status }: { status: ProgramStatus }) {
  return (
    <StatusDot
      online={status.state === "working"}
      warn={status.state === "needs_you"}
      bad={status.state === "failed"}
      className={status.state === "done" ? "bg-brand" : undefined}
    />
  )
}

/** A tab as it looked the last time, until its terminal says again what it is called and what its program does. */
export function TabSkeleton({ look }: { look: TabLook }) {
  return (
    <span className="flex min-w-0 items-center gap-x-1.5 overflow-hidden">
      <span className="flex min-w-0 items-center gap-2">
        <Skeleton className="h-3 max-w-full" style={{ width: look.width }} />
        {look.state && <Skeleton className="size-2 shrink-0 rounded-full" />}
      </span>
      {look.state && look.word && (
        <span className="shrink-0 text-xs max-md:hidden">
          <SentenceSkeleton>{statusWords[look.state]}</SentenceSkeleton>
        </span>
      )}
    </span>
  )
}

/** The same with its word, and what the program says, on hover. */
export function ProgramTip({ status }: { status: ProgramStatus }) {
  const word = statusWords[status.state]
  return (
    <HoverTip label={word} content={<ProgramDot status={status} />}>
      {word}
      {status.message && <span className="max-w-64">{status.message}</span>}
    </HoverTip>
  )
}
