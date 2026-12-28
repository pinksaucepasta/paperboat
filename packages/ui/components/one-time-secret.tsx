"use client"

import { DownloadSimpleIcon, WarningIcon } from "@phosphor-icons/react"
import { useState } from "react"
import { lineFade, scrollLine } from "@/components/command-block"
import { CopyIcons, useCopy } from "@/components/copy-button"
import { Button } from "@/components/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Label } from "@/components/label"
import { cn } from "@/lib/utils"

export type Secret = {
  /** Its name, when there is more to say than the title does. */
  label?: string
  value: string
  copyLabel?: string
  /** Also offer it as a file of this name. */
  file?: string
  /** Shown whole over several lines, for what a person writes down; otherwise one line that scrolls sideways. */
  wrap?: boolean
}

/**
 * Anything the server shows once: each value with Copy (and Download), then "I saved it", then the button that lets it
 * go. A dialog holding one ignores outside clicks and Escape, and shows no close button, while this is up.
 */
export function OneTimeSecret({
  secrets,
  children,
  action = "Done",
  onDone,
  onCancel,
  pending,
  error,
  start,
  className,
}: {
  secrets: Secret[]
  /** What to do with it, between the value and the confirmation. */
  children?: React.ReactNode
  /** The button the confirmation turns on. */
  action?: string
  onDone: () => void
  /** Only where nothing was made yet, so leaving loses nothing. */
  onCancel?: () => void
  pending?: boolean
  error?: React.ReactNode
  /** Buttons at the left, on a page. */
  start?: boolean
  className?: string
}) {
  const [saved, setSaved] = useState(false)
  return (
    <div className={cn("flex min-w-0 flex-col gap-4", className)}>
      {secrets.map((secret) => (
        <Value key={secret.value} {...secret} />
      ))}
      {children}
      <Label className="flex cursor-pointer items-center gap-2.5 text-sm">
        <Checkbox checked={saved} onCheckedChange={(on) => setSaved(on === true)} />I saved it
      </Label>
      {error}
      <div className={cn("flex gap-2", !start && "justify-end")}>
        {onCancel && (
          <Button type="button" size="lg" variant="outline" disabled={pending} onClick={onCancel}>
            Cancel
          </Button>
        )}
        <Button type="button" size="lg" disabled={!saved || pending} onClick={onDone}>
          {pending ? "Saving…" : action}
        </Button>
      </div>
    </div>
  )
}

function Value({ label, value, copyLabel = "Copy", file, wrap }: Secret) {
  const { copied, copy } = useCopy(value)
  const download = () => {
    const url = URL.createObjectURL(new Blob([`${value}\n`], { type: "text/plain" }))
    Object.assign(document.createElement("a"), { href: url, download: file }).click()
    URL.revokeObjectURL(url)
  }
  return (
    <div className="flex flex-col gap-3 rounded-lg bg-muted p-4">
      {label && (
        <span className="truncate text-sm font-medium" title={label}>
          {label}
        </span>
      )}
      {wrap ? (
        <code className="font-mono text-sm break-all whitespace-pre-wrap select-all" data-secret data-sentence>
          {value}
        </code>
      ) : (
        <div className="relative flex min-w-0">
          <code className={cn(scrollLine, "pr-8 font-mono text-sm select-all")} data-secret>
            {value}
          </code>
          <span aria-hidden className={cn("pointer-events-none absolute inset-y-0 right-0", lineFade)} />
        </div>
      )}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <Button type="button" size="lg" variant="outline" onClick={copy}>
          <CopyIcons copied={copied} data-icon="inline-start" />
          {copied ? "Copied" : copyLabel}
        </Button>
        {file && (
          <Button type="button" size="lg" variant="outline" onClick={download}>
            <DownloadSimpleIcon data-icon="inline-start" /> Download
          </Button>
        )}
        <span className="flex items-center gap-1.5 text-sm text-muted-foreground">
          <WarningIcon className="size-4 shrink-0 text-warning" />
          Copy it now. You won’t see it again.
        </span>
      </div>
    </div>
  )
}
