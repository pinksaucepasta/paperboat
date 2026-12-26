"use client"

import { useRouter } from "next/navigation"
import { useOwnerName } from "@/lib/api"
import { addressTips, phoneAddress } from "@/lib/machine-addresses"
import { phoneSystem, type PhoneMachine } from "@/lib/phones"
import { useShellState } from "@/lib/use-shell-state"
import { PhoneDot, RemovePhone, useRenamePhone } from "@/components/phone-rows"
import { Detail } from "@/components/detail"
import { DeviceIcon } from "@/components/device-icon"
import { SendFilesButton } from "@/components/files/file-dialogs"
import { Transfers } from "@/components/files/transfers"
import { MachineTags } from "@/components/machine-tags"
import { InfoTip } from "@/components/info-tip"
import { DangerRow, DangerZone, SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { TitleInPlace } from "@/components/in-place"

function Details({ children }: { children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title="Details" />
      <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">{children}</dl>
    </section>
  )
}

/**
 * A phone's page, laid out like a computer's Overview with only what applies to a phone: its name (renamed in place)
 * and tags,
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
        <div className="flex min-w-0 flex-1 basis-60 flex-col gap-2">
          <PhoneTitle phone={phone} />
          <MachineTags machine={phone} />
        </div>
        <SendFilesButton phone={phone} />
      </div>
      <Details>
        <Detail label="Name">{phone.alias}</Detail>
        {owner && <Detail label="Owner">{owner}</Detail>}
        {phone.tags && phone.tags.length > 0 && <Detail label="Tags">{phone.tags.join(", ")}</Detail>}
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
          <Detail label="App IP" tip={<InfoTip label="About App IP">{addressTips.phone}</InfoTip>} mono copy={phoneIp}>
            {phoneIp}
          </Detail>
        )}
        <Detail label="OS">{phoneSystem(phone)}</Detail>
        {/* What the app reports itself; a phone that has not yet leaves the row out rather than empty. */}
        {phone.app.model && <Detail label="Model">{phone.app.model}</Detail>}
        {phone.app.app_version && (
          <Detail label="Version" mono>
            {phone.app.app_version}
          </Detail>
        )}
        <Detail label="Added">
          <Time iso={phone.app.signed_in_at} />
        </Detail>
        {(phone.online || phone.last_seen_at) && (
          <Detail label="Last seen">{phone.online ? "Connected" : <Time iso={phone.last_seen_at!} relative />}</Detail>
        )}
        <Detail label="Machine ID" mono copy={phone.id}>
          {phone.id}
        </Detail>
      </Details>
      <Transfers scope={phone.id} />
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

/** The icon, the name (a pencil on hover renames it in place) and the status dot. */
function PhoneTitle({ phone }: { phone: PhoneMachine }) {
  const save = useRenamePhone(phone)
  return (
    <TitleInPlace
      name={phone.alias}
      icon={<DeviceIcon type={phone.device_type} className="mr-1 size-6" />}
      after={
        <PhoneDot
          phone={phone}
          letters={/^[a-z]/.test(phone.alias) ? "small" : undefined}
          className="ml-1.5 text-2xl"
        />
      }
      maxLength={120}
      save={(name) => save.mutateAsync(name)}
    />
  )
}
