import { HoverTip } from "@/components/hover-tip"
import { StatusDot } from "@/components/status-dot"
import { statusWords, type ProgramStatus } from "@/lib/terminal/details"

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
