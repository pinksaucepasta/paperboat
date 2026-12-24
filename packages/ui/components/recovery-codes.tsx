"use client"

import { DownloadSimpleIcon } from "@phosphor-icons/react"
import { CommandBlock } from "@/components/command-block"
import { Button } from "@/components/ui/button"

/** Recovery codes, shown once: copy them by clicking, or download them. */
export function RecoveryCodes({ codes }: { codes: string[] }) {
  const text = codes.join("\n")
  const download = () => {
    const url = URL.createObjectURL(new Blob([`${text}\n`], { type: "text/plain" }))
    const link = Object.assign(document.createElement("a"), { href: url, download: "paperboat-recovery-codes.txt" })
    link.click()
    URL.revokeObjectURL(url)
  }
  return (
    <div className="flex flex-col gap-2" data-recovery-codes>
      <CommandBlock command={text} label="Copy the recovery codes" wrap="words" />
      <Button type="button" variant="outline" size="lg" className="self-start" onClick={download}>
        <DownloadSimpleIcon data-icon="inline-start" />
        Download
      </Button>
    </div>
  )
}
