"use client"

import { FileDropZone } from "@/components/file-drop"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/dialog"

/**
 * Upload files and folders to the terminal's machine: drop them or choose them. They land in the machine's
 * Paperboat Inbox over the terminal's encrypted connection, and their paths are typed into the
 * terminal, where the upload's progress shows.
 */
export function UploadDialog({
  machineName,
  open,
  onOpenChange,
  onFiles,
}: {
  machineName: string
  open: boolean
  onOpenChange: (open: boolean) => void
  onFiles: (files: File[]) => void
}) {
  const take = (files: File[]) => {
    onOpenChange(false)
    onFiles(files)
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Upload to {machineName}</DialogTitle>
        </DialogHeader>
        <FileDropZone action="upload" onFiles={take} />
        <p className="text-xs text-muted-foreground">
          They land in the Paperboat Inbox and their paths are typed into the terminal. You can also drop or paste them
          there.
        </p>
      </DialogContent>
    </Dialog>
  )
}
