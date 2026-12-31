"use client"

import { useCount } from "@/lib/last-count"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { ApiError, useApiQuery } from "@/lib/api"
import { bucketMessage, bucketQuery, removeBucket, saveBucket, type TeamBucket } from "@/lib/team-bucket"
import { useFeature } from "@/lib/features"
import { sameHost } from "@/lib/same-host"
import { useTimeFormat } from "@/lib/use-time-format"
import { CommandBlock } from "@/components/command-block"
import { ConfirmAction } from "@/components/list-toolbar"
import { S3Fields } from "@/components/s3-fields"
import { Row, Section, SettingRow } from "@/components/section"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { DangerButton } from "@/components/danger-button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/dialog"
import { Switch } from "@/components/switch"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"
import { TextSkeleton } from "@/components/skeletons"

/**
 * Team → Storage: the team's own S3-compatible bucket, for terminal recordings and files that wait for an offline machine.
 * Owners and admins change it. The access key is stored encrypted and never shown; saving checks the bucket and names the step that fails.
 */
export function TeamStorage({
  team,
  admin,
  canManageBilling,
}: {
  team: string
  admin: boolean
  canManageBilling: boolean
}) {
  return <Bucket team={team} admin={admin} canManageBilling={canManageBilling} title="Bucket" />
}

/** Account → Storage: the same for your personal workspace, on a server that offers it. */
export function PersonalStorage() {
  return <Bucket admin title="Storage" />
}

function Bucket({
  team,
  admin,
  canManageBilling = true,
  title,
}: {
  team?: string
  admin: boolean
  canManageBilling?: boolean
  title: string
}) {
  const bucket = useApiQuery(bucketQuery(team))
  // On such a server files go to the server's storage until a bucket is connected.
  const serverStorage = useFeature("server_storage")
  const [editing, setEditing] = useShellState("team/team-storage.tsx:editing", false)
  const [removing, setRemoving] = useState(false)
  const queryClient = useQueryClient()
  // Whether one was connected the last time: its four rows, or the one line.
  const has = useCount("bucket", bucket.data === undefined ? undefined : Number(bucket.data !== null)) === 1
  if (bucket.error instanceof ApiError && bucket.error.code === "team_plan_required")
    return (
      <p className="rounded-lg bg-surface px-4 py-3 text-sm text-muted-foreground" data-storage-upgrade>
        The team bucket is part of the Team plan.{" "}
        {canManageBilling ? (
          <Link href="/billing" className="text-foreground underline underline-offset-4">
            Upgrade in Billing to turn it on.
          </Link>
        ) : (
          "Ask the owner or a billing admin to upgrade in Billing."
        )}
      </p>
    )
  if (bucket.isError) return <LoadError what="the bucket" error={bucket.error} retry={() => bucket.refetch()} />
  return (
    <div className="flex flex-col gap-10" data-team-storage>
      <Section
        title={title}
        info={{
          title: "What it holds",
          body: "Recordings, and files for machines that are offline (up to 30 days).",
        }}
        action={
          admin && (
            <span className="flex gap-2" inert={bucket.data === undefined}>
              {has && <DangerButton onClick={() => setRemoving(true)}>Disconnect bucket</DangerButton>}
              <Button variant="outline" onClick={() => setEditing(true)}>
                {has ? "Edit" : "Connect"}
              </Button>
            </span>
          )
        }
      >
        {bucket.data === undefined ? (
          has ? (
            ["Bucket", "Endpoint", "Access key ID", "Checked"].map((label) => (
              <Row key={label} label={label}>
                <TextSkeleton className="w-40" />
              </Row>
            ))
          ) : (
            <div className="border-b border-divider py-3">
              <TextSkeleton className="w-40" />
            </div>
          )
        ) : bucket.data === null ? (
          <p className="border-b border-divider py-3 text-sm text-muted-foreground" data-storage-empty>
            No bucket connected.{serverStorage && " Files go to the server’s storage."}
          </p>
        ) : (
          <BucketRows bucket={bucket.data} />
        )}
      </Section>
      {editing && <BucketDialog team={team} bucket={bucket.data ?? undefined} onClose={() => setEditing(false)} />}
      <ConfirmAction
        open={removing}
        onOpenChange={setRemoving}
        title="Disconnect the bucket?"
        description="Recordings already in the bucket stay there, and recordings stay on their machines."
        action="Disconnect"
        pending="Disconnecting…"
        mutation={{
          mutationFn: () => removeBucket(team),
          onSuccess: () => queryClient.invalidateQueries({ queryKey: bucketQuery(team).queryKey }),
        }}
      />
    </div>
  )
}

function BucketRows({ bucket }: { bucket: TeamBucket }) {
  const time = useTimeFormat()
  return (
    <>
      <Row label="Bucket">
        <span className="font-mono text-code" data-storage-bucket>
          {bucket.bucket}
          {bucket.prefix && `/${bucket.prefix}`}
        </span>
      </Row>
      <Row label="Endpoint">
        <span className="font-mono text-code">{bucket.endpoint}</span>
      </Row>
      <Row label="Access key ID">
        <span className="font-mono text-code">{bucket.access_key_id}</span>
      </Row>
      <Row label="Checked">{time.relative(bucket.checked_at)}</Row>
    </>
  )
}

function BucketDialog({ team, bucket, onClose }: { team?: string; bucket?: TeamBucket; onClose: () => void }) {
  const queryClient = useQueryClient()
  const [draft, setDraft] = useShellState("team/team-storage.tsx:draft", {
    endpoint: bucket?.endpoint ?? "",
    region: bucket?.region ?? "",
    bucket: bucket?.bucket ?? "",
    prefix: bucket?.prefix ?? "",
    access_key_id: bucket?.access_key_id ?? "",
    secret_access_key: "",
  })
  // The server uses a stored secret only at the host it was saved for.
  const keepsSecret = bucket !== undefined && sameHost(bucket.endpoint, draft.endpoint)
  const [pathStyle, setPathStyle] = useShellState("team/team-storage.tsx:pathStyle", bucket?.path_style ?? false)
  const save = useMutation({
    mutationFn: () =>
      saveBucket(team, {
        endpoint: draft.endpoint.trim(),
        region: draft.region.trim(),
        bucket: draft.bucket.trim(),
        prefix: draft.prefix.trim(),
        access_key_id: draft.access_key_id.trim(),
        secret_access_key: draft.secret_access_key,
        path_style: pathStyle,
      }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: bucketQuery(team).queryKey })
      onClose()
    },
  })
  // What a browser needs to replay recordings straight from the bucket.
  const cors = `[{
  "AllowedOrigins": [${JSON.stringify(window.location.origin)}],
  "AllowedMethods": ["GET"],
  "AllowedHeaders": ["*"]
}]`
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{bucket ? "Edit bucket" : "Connect a bucket"}</DialogTitle>
        </DialogHeader>
        <form
          className="flex min-w-0 flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            save.mutate()
          }}
        >
          <S3Fields
            id="bucket"
            value={draft}
            onChange={(name, value) => setDraft({ ...draft, [name]: value })}
            keepsSecret={keepsSecret}
          >
            <SettingRow
              label="Path-style addresses"
              description="For providers that need the bucket in the path, such as MinIO."
              htmlFor="bucket-path-style"
            >
              <Switch id="bucket-path-style" checked={pathStyle} onCheckedChange={setPathStyle} />
            </SettingRow>
            <p className="text-xs text-muted-foreground">
              The key must be able to put, get and delete objects. To replay in the browser, add this CORS rule to the
              bucket.
            </p>
            <CommandBlock command={cors} label="Copy CORS rule" />
          </S3Fields>
          {save.isError && (
            <p className="text-sm text-destructive">
              {<ErrorMessage error={save.error} message={bucketMessage(save.error)} />}
            </p>
          )}
          <DialogFooter>
            <Button type="button" size="lg" variant="outline" disabled={save.isPending} onClick={onClose}>
              Cancel
            </Button>
            <Button type="submit" size="lg" disabled={save.isPending}>
              {save.isPending ? (bucket ? "Saving…" : "Connecting…") : bucket ? "Save" : "Connect"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
