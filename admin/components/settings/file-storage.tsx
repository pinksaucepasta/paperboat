"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { ChoiceField } from "@/components/fields"
import { Label } from "@/components/label"
import { Facts, FactSkeleton, NeedsAttention, Panel } from "@/components/page"
import type { DialogControl } from "@/components/row-menu"
import { S3Fields } from "@/components/s3-fields"
import { Checkbox } from "@/components/ui/checkbox"
import { ApiError, operatorAction, useApiQuery, type Schemas } from "@/lib/api"
import { idempotencyKey } from "@/lib/request"
import { useCount } from "@/lib/last-count"
import { useEditing } from "@/lib/use-editing"

type Saved = Schemas["FileStorage"]

const path = "/v1/admin/settings/storage"
const places: Saved["place"][] = ["none", "here", "s3"]
const onServer = "On the server’s machine"

/** Where recordings, waiting files and support files are kept; a change holds from the next file on. */
export function FileStorage() {
  const query = useApiQuery<Saved>(["file-storage"], path)
  const [editing, setEditing] = useEditing(query)
  const saved = query.data
  const place = places[useCount("storage", saved && places.indexOf(saved.place), 1)]
  return (
    <Panel
      title="File storage"
      action={
        <Button
          size="lg"
          variant={place === "none" ? "default" : "outline"}
          disabled={!saved}
          onClick={() => setEditing(true)}
        >
          {place === "none" ? "Set storage" : "Change"}
        </Button>
      }
    >
      {query.isError && !saved ? (
        <ErrorBlock what="the file storage" error={query.error} retry={() => query.refetch()} />
      ) : place === "none" ? (
        <p className="text-sm text-muted-foreground">Files have no place to go until you set a storage.</p>
      ) : place === "here" ? (
        <Facts single rows={[["Files are kept", saved ? onServer : <FactSkeleton key="k" />]]} />
      ) : (
        <>
          <NeedsAttention
            name="storage-key"
            ready={Boolean(saved)}
            items={[
              saved?.key_lost && {
                key: "key",
                title: "The saved secret key can no longer be read",
                detail: "No file is stored or opened until you enter it again.",
                action: (
                  <Button size="lg" variant="outline" onClick={() => setEditing(true)}>
                    Enter key
                  </Button>
                ),
              },
            ]}
          />
          <Facts
            single
            rows={[
              ["Bucket", saved ? saved.bucket : <FactSkeleton key="b" />],
              ["Endpoint", saved ? saved.endpoint : <FactSkeleton key="e" />],
            ]}
          />
        </>
      )}
      {saved && editing && <EditDialog open onOpenChange={setEditing} saved={saved} />}
    </Panel>
  )
}

const origin = (text = "") => text.trim().replace(/\/$/, "").toLowerCase()

function EditDialog({ saved, ...control }: DialogControl & { saved: Saved }) {
  const [place, setPlace] = useState(saved.place === "here" ? "here" : "s3")
  const [draft, setDraft] = useState({
    endpoint: saved.endpoint ?? "",
    region: saved.region ?? "",
    bucket: saved.bucket ?? "",
    prefix: "",
    access_key_id: saved.access_key ?? "",
    secret_access_key: "",
  })
  const [pathStyle, setPathStyle] = useState(saved.path_style ?? false)
  // What the server says stays behind in the old storage; saving again is the yes.
  const [left, setLeft] = useState<string>()
  // The server keeps the secret key only for the address it was entered for.
  const keeps = saved.place === "s3" && !saved.key_lost && origin(draft.endpoint) === origin(saved.endpoint)
  const s3 = {
    endpoint: draft.endpoint.trim(),
    region: draft.region.trim(),
    bucket: draft.bucket.trim(),
    path_style: pathStyle,
    access_key: draft.access_key_id.trim(),
    secret_key: draft.secret_access_key.trim(),
  }
  return (
    <ActionDialog
      {...control}
      title={left ? "Change storage?" : saved.place === "none" ? "Set a file storage" : "Change the file storage"}
      description={left}
      target="file-storage"
      submitLabel={left ? "Change storage" : "Save"}
      pendingLabel="Checking…"
      valid={
        place === "here" ||
        ([s3.endpoint, s3.region, s3.bucket, s3.access_key].every(Boolean) && (keeps || s3.secret_key !== ""))
      }
      keepOpen
      run={async (h) => {
        try {
          await operatorAction("PUT", path, left ? { ...h, key: idempotencyKey() } : h, {
            place,
            ...(place === "s3" && s3),
            leave_files: left !== undefined,
          })
          control.onOpenChange(false)
        } catch (error) {
          if (!(error instanceof ApiError && error.code === "storage_files_left")) throw error
          setLeft(error.message)
        }
      }}
    >
      {!left && (
        <>
          {saved.has_here && (
            <ChoiceField
              label="Files are kept"
              value={place}
              options={[
                { value: "here", label: onServer },
                { value: "s3", label: "In an S3 bucket" },
              ]}
              onChange={setPlace}
            />
          )}
          {place === "s3" && (
            <S3Fields
              id="file-storage"
              value={draft}
              onChange={(name, value) => setDraft({ ...draft, [name]: value })}
              keepsSecret={keeps}
              wholeBucket
            >
              <Label className="flex items-center gap-2 text-sm">
                <Checkbox checked={pathStyle} onCheckedChange={(on) => setPathStyle(on === true)} />
                Path-style addresses
              </Label>
            </S3Fields>
          )}
        </>
      )}
    </ActionDialog>
  )
}
