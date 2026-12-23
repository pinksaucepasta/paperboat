"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { ApiError, useApiQuery } from "@/lib/api"
import { bucketMessage, bucketQuery, removeBucket, saveBucket, type TeamBucket } from "@/lib/team-bucket"
import { useFeature } from "@/lib/features"
import { sameHost } from "@/lib/same-host"
import { useTimeFormat } from "@/lib/use-time-format"
import { ConfirmAction } from "@/components/list-toolbar"
import { Row, Section, SettingRow } from "@/components/section"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { Switch } from "@/components/ui/switch"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * Team → Storage: the team's own S3-compatible bucket, where machines archive their terminal recordings. Owners and admins
 * change it. The access key is stored encrypted and never shown; saving checks the bucket and names the step that fails.
 */
export function TeamStorage({ team, admin }: { team: string; admin: boolean }) {
  return <Bucket team={team} admin={admin} title="Bucket" />
}

/** Account → Storage: the same for your personal workspace, on a server that offers it. */
export function PersonalStorage() {
  return <Bucket admin title="Storage" />
}

function Bucket({ team, admin, title }: { team?: string; admin: boolean; title: string }) {
  const bucket = useApiQuery(bucketQuery(team))
  // On such a server files go to the server's storage until a bucket is connected.
  const serverStorage = useFeature("server_storage")
  const [editing, setEditing] = useShellState("team/team-storage.tsx:editing", false)
  const [removing, setRemoving] = useState(false)
  const queryClient = useQueryClient()
  if (bucket.error instanceof ApiError && bucket.error.code === "team_plan_required")
    return (
      <p className="rounded-lg bg-surface px-4 py-3 text-sm text-muted-foreground" data-storage-upgrade>
        The team bucket is part of the Teams plan.{" "}
        <Link href="/billing" className="text-foreground underline underline-offset-4">
          Upgrade
        </Link>
      </p>
    )
  if (bucket.isError) return <LoadError what="the bucket" error={bucket.error} retry={() => bucket.refetch()} />
  return (
    <div className="flex flex-col gap-10" data-team-storage>
      <Section
        title={title}
        action={
          admin && bucket.data !== undefined ? (
            <Button size="lg" variant={bucket.data ? "outline" : "default"} onClick={() => setEditing(true)}>
              {bucket.data ? "Edit" : "Connect"}
            </Button>
          ) : undefined
        }
      >
        {bucket.data === undefined ? (
          <Row label="Bucket">
            <Skeleton className="my-0.5 h-4 w-40" />
          </Row>
        ) : bucket.data === null ? (
          <p className="border-b border-divider py-3 text-sm text-muted-foreground" data-storage-empty>
            No bucket connected.{serverStorage && " Files go to the server’s storage."}
          </p>
        ) : (
          <BucketRows bucket={bucket.data} />
        )}
      </Section>
      {bucket.data && admin && (
        <Button variant="ghost" className="self-start text-destructive" onClick={() => setRemoving(true)}>
          Disconnect bucket
        </Button>
      )}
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
  const field = (name: keyof typeof draft, label: React.ReactNode, props: React.ComponentProps<typeof Input> = {}) => (
    <Field className="gap-1.5">
      <FieldLabel htmlFor={`bucket-${name}`}>{label}</FieldLabel>
      <Input
        id={`bucket-${name}`}
        value={draft[name]}
        onChange={(event) => setDraft({ ...draft, [name]: event.target.value })}
        autoComplete="off"
        spellCheck={false}
        {...props}
      />
    </Field>
  )
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{bucket ? "Edit bucket" : "Connect a bucket"}</DialogTitle>
        </DialogHeader>
        <form
          className="flex flex-col gap-4"
          onSubmit={(event) => {
            event.preventDefault()
            save.mutate()
          }}
        >
          {field("endpoint", "Endpoint", {
            type: "url",
            required: true,
            placeholder: "https://s3.eu-central-1.amazonaws.com",
          })}
          <div className="grid grid-cols-2 gap-3">
            {field("region", "Region", { required: true })}
            {field("bucket", "Bucket", { required: true })}
          </div>
          {field("prefix", <>Folder <span className="font-normal text-muted-foreground">Optional</span></>)}
          {field("access_key_id", "Access key ID", { required: true })}
          {field(
            "secret_access_key",
            "Secret access key",
            {
              placeholder: keepsSecret ? "Unchanged" : undefined,
              type: "password",
              required: !keepsSecret,
            },
          )}
          <SettingRow label="Path-style addresses" description="For providers that need the bucket in the path, such as MinIO." htmlFor="bucket-path-style">
            <Switch id="bucket-path-style" checked={pathStyle} onCheckedChange={setPathStyle} />
          </SettingRow>
          <p className="text-xs text-muted-foreground">
            The key must be able to put, get and delete objects. To replay in the browser, allow GET from{" "}
            {window.location.origin} in the bucket’s CORS rules.
          </p>
          {save.isError && (
            <p className="text-sm text-destructive">
              {<ErrorMessage error={save.error} message={bucketMessage(save.error)} />}
            </p>
          )}
          <DialogFooter>
            <Button type="submit" size="lg" disabled={save.isPending}>
              {save.isPending ? "Checking…" : bucket ? "Save" : "Connect"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
