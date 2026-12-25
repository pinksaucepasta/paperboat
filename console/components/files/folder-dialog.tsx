"use client"

import { DownloadSimpleIcon } from "@phosphor-icons/react"
import dynamic from "next/dynamic"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { inboxFolderQuery, type InboxFile } from "@/lib/files"
import { Button } from "@/components/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { LoadError } from "@/components/load-error"
import { Skeleton } from "@/components/ui/skeleton"

const loading = (
  <div className="flex flex-col gap-3 py-2" aria-hidden>
    {[48, 36, 56, 40].map((width) => (
      <Skeleton key={width} className="h-4" style={{ width: `${width}%` }} />
    ))}
  </div>
)

/** The tree is a large library, so it is loaded with the first folder somebody opens. */
const FolderTree = dynamic(() => import("@/components/files/folder-tree"), { ssr: false, loading: () => loading })

/** A folder in a machine's Inbox: its folders open in place, each read from the machine when it is opened. */
export function FolderDialog({
  machine,
  folder,
  onDownload,
  onClose,
}: {
  machine: { id: string; alias: string }
  folder: InboxFile
  onDownload: () => void
  onClose: () => void
}) {
  const workspace = useWorkspace()?.id
  const top = useApiQuery({
    ...inboxFolderQuery(machine.id, workspace ?? "", folder.id),
    enabled: Boolean(workspace),
  })
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-2xl" data-inbox-folder>
        <DialogHeader>
          <DialogTitle className="truncate pr-8">{folder.name}</DialogTitle>
        </DialogHeader>
        {top.data && workspace ? (
          top.data.total ? (
            <FolderTree machine={machine} workspace={workspace} folder={folder} top={top.data} />
          ) : (
            <p className="py-8 text-center text-sm text-muted-foreground">This folder is empty</p>
          )
        ) : top.isError ? (
          <LoadError what={folder.name} error={top.error} retry={() => top.refetch()} />
        ) : (
          loading
        )}
        <DialogFooter>
          <Button size="lg" variant="secondary" onClick={onDownload}>
            <DownloadSimpleIcon data-icon="inline-start" />
            Download folder
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
