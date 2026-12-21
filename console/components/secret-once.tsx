"use client"

import { WarningIcon } from "@phosphor-icons/react"
import { useCopy, CopyIcons } from "@/components/copy-button"
import { Button } from "@/components/ui/button"

/** A secret the server never shows again: the value, one obvious Copy, and why to copy it now. */
export function SecretOnce({ secret, label = "Copy token" }: { secret: string; label?: string }) {
  const { copied, copy } = useCopy(secret)
  return (
    <div className="flex flex-col gap-3 rounded-lg bg-muted p-4">
      <code className="font-mono text-sm break-all select-all" data-secret>
        {secret}
      </code>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <Button size="lg" onClick={copy}>
          <CopyIcons copied={copied} className="text-current" />
          {copied ? "Copied" : label}
        </Button>
        <span className="flex items-center gap-1.5 text-sm text-muted-foreground">
          <WarningIcon className="size-4 shrink-0 text-warning" />
          Copy it now. You won’t see it again.
        </span>
      </div>
    </div>
  )
}
