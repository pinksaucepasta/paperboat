"use client"

import { FolderIcon } from "@phosphor-icons/react"
import { useRef } from "react"
import { errorToast } from "@/components/error-reference"
import { Button } from "@/components/button"
import { pickedFolder } from "@/lib/folder-upload"

/** Beside a drop zone: a browser's file field takes files or a folder, never both. */
export function ChooseFolder({ disabled, onFolder }: { disabled?: boolean; onFolder: (folder: File) => void }) {
  const input = useRef<HTMLInputElement>(null)
  return (
    <>
      <Button variant="secondary" size="lg" disabled={disabled} onClick={() => input.current?.click()}>
        <FolderIcon data-icon="inline-start" />
        Choose a folder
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
          try {
            const folder = pickedFolder(files)
            if (folder) onFolder(folder)
          } catch (error) {
            errorToast("Couldn’t take the folder", error as Error)
          }
        }}
      />
    </>
  )
}
