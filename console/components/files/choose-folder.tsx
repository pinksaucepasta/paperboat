"use client"

import { FolderIcon } from "@phosphor-icons/react"
import { useRef } from "react"
import { Button } from "@/components/button"

/** Beside a drop zone: a browser's file field takes files or a folder, never both, and one folder at a time. */
export function ChooseFolder({
  disabled,
  another,
  onChoose,
}: {
  disabled?: boolean
  another?: boolean
  onChoose: (files: File[]) => void
}) {
  const input = useRef<HTMLInputElement>(null)
  if (typeof HTMLInputElement === "undefined" || !("webkitdirectory" in HTMLInputElement.prototype)) return null
  return (
    <>
      <Button variant="secondary" size="lg" disabled={disabled} onClick={() => input.current?.click()}>
        <FolderIcon data-icon="inline-start" />
        {another ? "Add a folder" : "Choose a folder"}
      </Button>
      <input
        ref={(element) => {
          input.current = element
          if (element) element.webkitdirectory = true
        }}
        type="file"
        hidden
        aria-label="Folder"
        onChange={(event) => {
          const files = Array.from(event.currentTarget.files ?? [])
          event.currentTarget.value = ""
          onChoose(files)
        }}
      />
    </>
  )
}
