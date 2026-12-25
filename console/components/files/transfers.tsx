"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { meQuery, useApiQuery, useMachines, usePhones, useWorkspace } from "@/lib/api"
import { cancelRequest, fileKeys, requestsQuery, waitingText, type InboxRequest } from "@/lib/files"
import { waitingFiles, type PhoneMachine } from "@/lib/phones"
import { RequestFileName } from "@/components/files/request-files"
import { formatBytes } from "@/lib/format"
import { pauseText, transferModesLive } from "@/lib/transfer-mode"
import { useNow } from "@/lib/use-now"
import { errorToast } from "@/components/error-reference"
import { Button } from "@/components/button"
import { SectionHeading } from "@/components/section"

/**
 * Transfers in progress (approved Team Inbox requests that are sending, paused or failed), to or
 * from your machines, with how far each got. Paused ones say what they wait for. Files that a machine or storage keeps
 * for a computer that is offline are listed until they arrive; their sender can cancel them. Files a phone has not
 * collected are one line per phone: the server knows how many they are and where, not their names.
 */
export function Transfers({ scope }: { scope?: string | null }) {
  const workspace = useWorkspace()
  const { data: me } = useApiQuery(meQuery)
  const machines = useMachines()
  const requests = useApiQuery({
    ...requestsQuery(workspace?.id ?? ""),
    enabled: Boolean(workspace) && transferModesLive.progress,
  })
  const phones = usePhones(workspace?.kind === "personal")
  const waiting = (phones.data ?? []).filter((phone) => phone.phone.waiting_files > 0 && (!scope || phone.id === scope))
  const now = useNow(60_000)
  // A failed transfer stays listed only until its request expires; after that it can't be retried.
  const running = (requests.data ?? []).filter(
    (request) =>
      (waits(request, me?.id) ||
        (request.status === "approved" &&
          (["sending", "paused"].includes(request.transfer_state ?? "") ||
            (request.transfer_state === "failed" && Date.parse(request.expires_at) > now)))) &&
      (request.sender_account === me?.id || request.recipient_account === me?.id) &&
      (!scope || request.destination_machine_id === scope || request.source_machine_id === scope),
  )
  if (!transferModesLive.progress || !(running.length || waiting.length)) return null
  const aliasOf = (id: string, name?: string) =>
    machines.data?.find((entry) => entry.id === id)?.alias ?? name ?? "a removed machine"
  return (
    <div className="flex flex-col gap-2">
      <SectionHeading title="Transfers" />
      <div className="flex flex-col divide-y divide-divider rounded-lg bg-surface px-4" data-transfers>
        {running.map((request) => (
          <TransferRow
            key={request.request_id}
            request={request}
            from={aliasOf(request.source_machine_id, request.source_machine_name)}
            to={aliasOf(request.destination_machine_id, request.destination_machine_name)}
            mine={request.sender_account === me?.id}
          />
        ))}
        {waiting.map((phone) => (
          <PhoneRow key={phone.id} phone={phone} />
        ))}
      </div>
    </div>
  )
}

/** Files kept until their computer is back. What the recipient still has to answer is under "Waiting for you". */
const waits = (request: InboxRequest, account?: string) =>
  Boolean(waitingText(request, "")) && (request.status !== "pending" || request.sender_account === account)

function TransferRow({ request, from, to, mine }: { request: InboxRequest; from: string; to: string; mine: boolean }) {
  const waiting = waitingText(request, to)
  const total = request.total_bytes
  const done = request.committed_bytes ?? 0
  if (waiting)
    return (
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 py-3 text-sm">
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <div className="flex min-w-0 items-baseline gap-1">
            <RequestFileName request={request} />
            <span className="shrink-0 text-muted-foreground">to {to}</span>
          </div>
          <span className="text-xs text-muted-foreground">
            {formatBytes(total)} · {waiting}
          </span>
        </div>
        {mine && <CancelSend request={request} to={to} />}
      </div>
    )
  return (
    <div className="flex flex-col gap-1 py-3 text-sm">
      <div className="flex min-w-0 items-baseline gap-1">
        <RequestFileName request={request} />
        <span className="shrink-0 text-muted-foreground">to {to}</span>
      </div>
      <span className="text-xs text-muted-foreground">
        {formatBytes(done)} of {formatBytes(total)}
        {request.transfer_state === "sending" && " · Sending"}
        {request.transfer_state === "failed" && ` · Failed. Send the file again from ${from}.`}
      </span>
      {request.transfer_state === "paused" && <span className="text-xs">{pauseText(request.pause_reason, to)}</span>}
    </div>
  )
}

function PhoneRow({ phone }: { phone: PhoneMachine }) {
  const on = phone.phone.waiting_on.join(", ")
  return (
    <div className="flex flex-col gap-1 py-3 text-sm">
      <div className="flex min-w-0 items-baseline gap-1">
        <span className="shrink-0">{waitingFiles(phone)}</span>
        <span className="truncate text-muted-foreground">to {phone.alias}</span>
      </div>
      <span className="text-xs text-muted-foreground">
        {formatBytes(phone.phone.waiting_bytes)} · Waiting on {on}, which must be on. If they do not arrive, open
        Paperboat on {phone.alias}.
      </span>
    </div>
  )
}

function CancelSend({ request, to }: { request: InboxRequest; to: string }) {
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const cancel = useMutation({
    mutationFn: () => cancelRequest(request),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: fileKeys.requests(workspace?.id ?? "") })
      toast.success(`Canceled. ${to} doesn’t get the files.`)
    },
    onError: (error) => errorToast("Couldn’t cancel the send", error),
  })
  return (
    <Button variant="secondary" disabled={cancel.isPending} onClick={() => cancel.mutate()}>
      Cancel
    </Button>
  )
}
