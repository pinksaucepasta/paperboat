"use client"

import { CheckCircleIcon, CircleNotchIcon, XCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { useRouter, useSearchParams } from "next/navigation"
import { useState } from "react"
import { api, ApiError, useApiQuery, workspacesQuery, type Data, type Workspace } from "@/lib/api"
import { Email } from "@/components/email"
import { BrandScreen, Heading, Outcome, brandPrimary, brandSecondary } from "@/components/brand-screen"
import { Button } from "@/components/button"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { NewMachineAccess } from "@/components/team/new-machine-access"
import { WorkspacePicker } from "@/components/workspace-picker"
import { useTrack } from "@/lib/analytics"
import { ErrorMessage } from "@/components/error-reference"
import { signInPath } from "@/lib/api-error"

type DeviceRequest = Data<"/v1/auth/device/requests/{user_code}">

const requestPath = (code: string) => `auth/device/requests/${encodeURIComponent(code)}`

/**
 * The page `pb login` and the installer open. A computer that is not on your account yet asks to
 * join it: you choose the workspace and approve. A machine that is already added only signs in
 * again. Without a code in the link, asks for the code the terminal printed.
 */
export function CliAuthorize() {
  const code = useSearchParams().get("code")?.trim().toUpperCase() ?? ""
  return <BrandScreen>{code ? <Request code={code} /> : <CodeForm />}</BrandScreen>
}

/** To what the computer belongs now: your personal account, or a team. */
export function WhoseComputer({
  computer,
  enroll,
  team,
  email,
}: {
  computer: string
  enroll: boolean
  team?: string
  email: string
}) {
  const address = <Email value={email} revealable />
  if (!enroll)
    return (
      <>
        {computer} is signed in as {address}.
      </>
    )
  if (!team)
    return (
      <>
        {computer} now belongs to your personal account, {address}.
      </>
    )
  return (
    <>
      {computer} now belongs to the team {team}. You are signed in as {address}.
    </>
  )
}

function CodeForm() {
  const router = useRouter()
  const [value, setValue] = useState("")
  return (
    <form
      className="flex flex-col gap-5"
      onSubmit={(event) => {
        event.preventDefault()
        if (value.trim()) router.replace(`/cli/authorize?code=${encodeURIComponent(value.trim().toUpperCase())}`)
      }}
    >
      <Heading title="Add this computer" text="Enter the code shown in your terminal." />
      <Field>
        <FieldLabel htmlFor="cli-code" className="text-white/85">
          Code
        </FieldLabel>
        <Input
          id="cli-code"
          autoFocus
          autoComplete="off"
          spellCheck={false}
          className="border-white/30 bg-white/10 font-mono text-white uppercase placeholder:text-white/50"
          value={value}
          onChange={(event) => setValue(event.target.value)}
        />
      </Field>
      <Button type="submit" size="lg" className={brandPrimary} disabled={!value.trim()}>
        Continue
      </Button>
    </form>
  )
}

function Request({ code }: { code: string }) {
  const client = useQueryClient()
  const key = ["cli-authorize", code]
  const request = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => api<DeviceRequest>(requestPath(code), { signal }),
    retry: false,
  })
  const workspaces = useApiQuery(workspacesQuery)
  const track = useTrack()
  const decide = useMutation({
    mutationFn: ({ decision, workspaceId }: { decision: "approve" | "deny"; workspaceId?: string }) =>
      api<DeviceRequest>(`${requestPath(code)}/${decision}`, {
        method: "POST",
        ...(workspaceId && {
          headers: { "content-type": "application/json" },
          body: JSON.stringify({ workspace_id: workspaceId }),
        }),
      }),
    onSuccess: (data) => {
      if (data.state === "approved") track("cli_approved", { enroll: data.enroll })
      client.setQueryData(key, data)
    },
  })

  if (request.isError) return <Failure error={request.error} />
  if (request.isPending || workspaces.isPending) {
    return <CircleNotchIcon className="mx-auto size-5 animate-spin text-white/75" />
  }

  const data = request.data
  const names = new Map((workspaces.data ?? []).map((workspace) => [workspace.id, workspace.name]))
  const workspaceName = (id: string) => names.get(id) ?? (id === "personal" ? "Personal" : id)
  const device = `${data.client_label} (${data.os})`
  if (data.state === "approved" || data.state === "consumed") {
    return (
      <Outcome
        icon={<CheckCircleIcon className="size-8 text-white" />}
        title={data.enroll ? `Added to ${workspaceName(data.workspace_id)}` : "Signed in"}
      >
        {data.enroll && data.admission === "pending" ? (
          `${data.client_label} is waiting for an owner or admin of ${workspaceName(data.workspace_id)} to approve it. You can close this tab and return to your terminal.`
        ) : (
          <>
            <WhoseComputer
              computer={data.client_label}
              enroll={data.enroll}
              team={data.workspace_id === "personal" ? undefined : workspaceName(data.workspace_id)}
              email={data.account.email}
            />{" "}
            You can close this tab and return to your terminal.
          </>
        )}
      </Outcome>
    )
  }
  if (data.state === "denied") {
    return (
      <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="Sign-in denied">
        {device} was not signed in. Run <Login /> again if this was a mistake.
      </Outcome>
    )
  }
  if (data.state === "expired") return <Expired />

  if (data.confirm_email) return <ConfirmEmail email={data.account.email} code={code} />

  return (
    <Pending
      data={data}
      device={device}
      workspaces={workspaces.data ?? []}
      workspaceName={workspaceName}
      busy={decide.isPending}
      error={decide.isError ? decide.error : undefined}
      onDecide={(decision, workspaceId) => decide.mutate({ decision, workspaceId })}
    />
  )
}

/** A company's sign-in made this account: its person signs in to it once, comes back here and then adds the computer. */
function ConfirmEmail({ email, code }: { email: string; code: string }) {
  return (
    <div className="flex flex-col gap-5">
      <Heading
        title="Confirm your email first"
        text={
          <>
            Sign in once with <Email value={email} revealable className="font-medium break-words text-white" />. Then
            you can add this computer.
          </>
        }
      />
      <Button
        size="lg"
        className={brandPrimary}
        nativeButton={false}
        render={<a href={signInPath(`/cli/authorize?code=${encodeURIComponent(code)}`)} />}
      >
        Sign in
      </Button>
      <p className="text-sm text-white/75">Only your company’s page opens? Contact support.</p>
    </div>
  )
}

function Pending({
  data,
  device,
  workspaces,
  workspaceName,
  busy,
  error,
  onDecide,
}: {
  data: DeviceRequest
  device: string
  workspaces: Workspace[]
  workspaceName: (id: string) => string
  busy: boolean
  error: Error | undefined
  onDecide: (decision: "approve" | "deny", workspaceId?: string) => void
}) {
  const [choice, setChoice] = useState<string>()
  const asked = workspaces.some((workspace) => workspace.id === data.requested_workspace)
  const workspaceId = choice ?? (asked ? data.requested_workspace : "personal")
  const chosen = workspaces.find((workspace) => workspace.id === workspaceId)
  const machine = data.enrolled_machine

  return (
    <div className="flex flex-col gap-5">
      <Heading
        title={data.enroll ? "Add this computer?" : "Sign in again?"}
        text={
          <>
            <span className="font-medium text-white">{device}</span>{" "}
            {data.enroll ? "wants to join your Paperboat account" : "wants to sign in to your Paperboat account"}{" "}
            <Email value={data.account.email} revealable className="font-medium text-white" />.
          </>
        }
      />
      {data.enroll && (
        <Field>
          <FieldLabel className="text-white/85">Workspace</FieldLabel>
          <WorkspacePicker
            tone="brand"
            workspaces={workspaces}
            value={workspaceId}
            onChange={setChoice}
            disabled={busy}
          />
          {chosen?.kind === "team" && <NewMachineAccess team={chosen} tone="brand" />}
        </Field>
      )}
      {machine && (
        <Field>
          <FieldLabel className="text-white/85">Already added</FieldLabel>
          <p className="line-clamp-3 text-base" title={machine.workspaces.map(workspaceName).join(", ")}>
            {machine.alias} · {machine.workspaces.map(workspaceName).join(", ")}
          </p>
        </Field>
      )}
      <Field>
        <FieldLabel className="text-white/85">Code</FieldLabel>
        <p className="font-mono text-2xl tracking-[0.2em]">{data.user_code}</p>
        <FieldDescription className="text-white/75">
          Approve only if this matches the code in your terminal.
        </FieldDescription>
      </Field>
      {error && (
        <p className="text-sm font-medium text-white">
          <ErrorMessage error={error} />
        </p>
      )}
      <div className="flex gap-2">
        <Button
          size="lg"
          variant="outline"
          className={`flex-1 ${brandSecondary}`}
          disabled={busy}
          onClick={() => onDecide("deny")}
        >
          Deny
        </Button>
        <Button
          size="lg"
          className={`flex-1 ${brandPrimary}`}
          disabled={busy}
          onClick={() => onDecide("approve", data.enroll ? workspaceId : undefined)}
        >
          {data.enroll ? "Add" : "Sign in"}
        </Button>
      </div>
    </div>
  )
}

function Failure({ error }: { error: Error }) {
  const status = error instanceof ApiError ? error.status : 0
  if (status === 410) return <Expired />
  if (status === 404) {
    return (
      <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="Code not found">
        Check the code in your terminal, or run <Login /> again for a new one.
      </Outcome>
    )
  }
  return (
    <Outcome icon={<XCircleIcon className="size-8 text-white" />} title="Couldn’t load the request">
      <ErrorMessage error={error} />
      <span className="block">Reload the page to try again.</span>
    </Outcome>
  )
}

const Login = () => <code className="font-mono text-[0.95em] whitespace-nowrap text-white">pb login</code>

function Expired() {
  return (
    <Outcome icon={<XCircleIcon className="size-8 text-white/75" />} title="This code expired">
      Run <Login /> again for a new code.
    </Outcome>
  )
}
