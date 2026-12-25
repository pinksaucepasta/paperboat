"use client"

import { CheckIcon, CircleNotchIcon, PencilSimpleIcon, XIcon } from "@phosphor-icons/react"
import { useRouter } from "next/navigation"
import { useOwnerName } from "@/lib/api"
import { addressTips, phoneAddress } from "@/lib/machine-addresses"
import { phoneSystem, waitingFiles, type PhoneMachine } from "@/lib/phones"
import { formatBytes } from "@/lib/format"
import { useShellState } from "@/lib/use-shell-state"
import { PhoneDot, RemovePhone, useRenamePhone } from "@/components/phone-rows"
import { Detail } from "@/components/detail"
import { DeviceIcon } from "@/components/device-icon"
import { SendFilesButton } from "@/components/files/file-dialogs"
import { InfoTip } from "@/components/info-tip"
import { DangerRow, DangerZone, SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Input } from "@/components/input"
import { ErrorMessage } from "@/components/error-reference"
import { PageTitle } from "@/components/page-main"

function Details({ children }: { children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title="Details" />
      <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">{children}</dl>
    </section>
  )
}

/**
 * A phone's page, laid out like a computer's Overview with only what applies to a phone: its name (renamed in place),
 * Send files where a computer has New terminal, what it is and what waits for it, and removing it. A phone hosts
 * nothing, so it has no tabs.
 */
export function PhonePage({ phone }: { phone: PhoneMachine }) {
  const router = useRouter()
  const [confirming, setConfirming] = useShellState("phone-page.tsx:confirming", false)
  const owner = useOwnerName(phone)
  const computerIp = phone.assigned_ip
  const phoneIp = phoneAddress(computerIp)
  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
      <div className="flex flex-wrap items-start gap-4">
        <div className="flex min-w-0 flex-1 basis-60 flex-col">
          <PhoneTitle phone={phone} />
        </div>
        <SendFilesButton phone={phone} variant="secondary" />
      </div>
      <Details>
        <Detail label="Name">{phone.alias}</Detail>
        {owner && <Detail label="Owner">{owner}</Detail>}
        {computerIp && (
          <Detail
            label="Computer IP"
            tip={<InfoTip label="About Computer IP">{addressTips.computer}</InfoTip>}
            mono
            copy={computerIp}
          >
            {computerIp}
          </Detail>
        )}
        {phoneIp && (
          <Detail
            label="Phone IP"
            tip={<InfoTip label="About Phone IP">{addressTips.phone}</InfoTip>}
            mono
            copy={phoneIp}
          >
            {phoneIp}
          </Detail>
        )}
        <Detail label="OS">{phoneSystem(phone)}</Detail>
        {/* What the app reports itself; a phone that has not yet leaves the row out rather than empty. */}
        {phone.phone.model && <Detail label="Model">{phone.phone.model}</Detail>}
        {phone.phone.app_version && (
          <Detail label="Version" mono>
            {phone.phone.app_version}
          </Detail>
        )}
        <Detail label="Added">
          <Time iso={phone.phone.signed_in_at} />
        </Detail>
        {(phone.online || phone.last_seen_at) && (
          <Detail label="Last seen">{phone.online ? "Connected" : <Time iso={phone.last_seen_at!} relative />}</Detail>
        )}
        {phone.phone.waiting_files > 0 && (
          <Detail label="Files waiting">
            <span className="inline-flex max-w-full items-center gap-1.5">
              <span className="truncate">
                {waitingFiles(phone)} ({formatBytes(phone.phone.waiting_bytes)}) on {phone.phone.waiting_on.join(", ")}
              </span>
              <InfoTip label="About waiting files">
                They arrive by themselves while the machine that holds them is online. If they do not, open Paperboat on{" "}
                {phone.alias}.
              </InfoTip>
            </span>
          </Detail>
        )}
        <Detail label="Machine ID" mono copy={phone.id}>
          {phone.id}
        </Detail>
      </Details>
      <DangerZone>
        <DangerRow
          title="Remove machine"
          description="It is signed out right away. To use it again, sign in from the app."
          action="Remove machine"
          onAction={() => setConfirming(true)}
        />
        {confirming && (
          <RemovePhone phone={phone} onClose={() => setConfirming(false)} onDone={() => router.push("/")} />
        )}
      </DangerZone>
    </div>
  )
}

const inPlace =
  "h-auto rounded-none border-0 border-b border-dashed border-border bg-transparent px-0 shadow-none focus-visible:border-ring focus-visible:ring-0 dark:bg-transparent"

/** The icon, the name (a pencil on hover renames it in place) and the status dot. */
function PhoneTitle({ phone }: { phone: PhoneMachine }) {
  const [editing, setEditing] = useShellState("phone-page.tsx:editing", false)
  const [name, setName] = useShellState("phone-page.tsx:name", phone.alias)
  const final = name.trim()
  const save = useRenamePhone(phone, () => setEditing(false))
  const submit = () => (final === phone.alias ? setEditing(false) : final && save.mutate(final))
  if (!editing)
    return (
      <div className="group/title flex min-w-0 items-center gap-1">
        <DeviceIcon type={phone.device_type} className="mr-1 size-6" />
        <PageTitle>{phone.alias}</PageTitle>
        <PhoneDot
          phone={phone}
          letters={/^[a-z]/.test(phone.alias) ? "small" : undefined}
          className="ml-1.5 text-2xl"
        />
        <Button
          variant="ghost"
          size="icon-lg"
          aria-label="Rename"
          onClick={() => {
            setName(phone.alias)
            setEditing(true)
          }}
          className="text-muted-foreground opacity-0 transition-opacity group-hover/title:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100"
        >
          <PencilSimpleIcon className="size-4" />
        </Button>
      </div>
    )
  return (
    <form
      className="flex min-w-0 flex-col gap-1"
      onSubmit={(event) => {
        event.preventDefault()
        submit()
      }}
      onKeyDown={(event) => event.key === "Escape" && !save.isPending && setEditing(false)}
    >
      <div className="flex min-w-0 items-center gap-1">
        <DeviceIcon type={phone.device_type} className="mr-1 size-6" />
        <Input
          autoFocus
          aria-label="Name"
          value={name}
          maxLength={120}
          onChange={(event) => setName(event.target.value)}
          aria-invalid={!final}
          size={Math.max(name.length, 4)}
          className={`${inPlace} w-auto max-w-full min-w-0 py-0 font-heading text-2xl font-semibold tracking-tight md:text-2xl`}
          autoComplete="off"
          spellCheck={false}
        />
        <Button type="submit" variant="ghost" size="icon-lg" aria-label="Save" disabled={!final || save.isPending}>
          {save.isPending ? <CircleNotchIcon className="size-4 animate-spin" /> : <CheckIcon className="size-4" />}
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon-lg"
          aria-label="Cancel"
          onClick={() => setEditing(false)}
          disabled={save.isPending}
        >
          <XIcon className="size-4" />
        </Button>
      </div>
      {save.isError && (
        <p className="text-xs text-destructive">
          <ErrorMessage error={save.error} />
        </p>
      )}
    </form>
  )
}
