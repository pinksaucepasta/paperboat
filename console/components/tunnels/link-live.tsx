"use client"

import { ArrowSquareOutIcon, CheckCircleIcon } from "@phosphor-icons/react"
import { hostOf } from "@/lib/tunnels"
import { CopyRow } from "@/components/copy-button"
import { AddressText } from "@/components/tunnels/link-page"
import { Button } from "@/components/ui/button"

/** Something that can be opened now: its address and who can open it. */
export function LinkLive({
  title,
  endpoint,
  who,
  note,
  waiting,
  onDone,
}: {
  title: string
  endpoint: string
  who: string
  note?: React.ReactNode
  /** What it still waits for, such as an app that does not answer yet. */
  waiting?: string
  onDone: () => void
}) {
  return (
    <div className="flex flex-col items-center gap-3 py-4 text-center">
      <CheckCircleIcon weight="fill" className="size-10 text-success" />
      <p className="max-w-full font-medium break-words">{title}</p>
      <CopyRow value={endpoint} className="max-w-full font-mono text-code">
        {/* Whole on a phone too: a port at its end must be readable. */}
        <span className="block whitespace-normal wrap-anywhere">
          <AddressText value={hostOf(endpoint)} />
        </span>
      </CopyRow>
      <p className="text-sm text-muted-foreground">{who}</p>
      {note && <div className="w-full text-xs text-muted-foreground">{note}</div>}
      {waiting && <p className="text-xs text-muted-foreground">{waiting}</p>}
      <div className="mt-1 flex gap-2">
        <Button variant="secondary" size="lg" onClick={onDone}>
          Done
        </Button>
        {/^https?:/.test(endpoint) && (
          <Button size="lg" render={<a href={endpoint} target="_blank" rel="noopener" />} nativeButton={false}>
            <ArrowSquareOutIcon data-icon="inline-start" />
            Open
          </Button>
        )}
      </div>
    </div>
  )
}
