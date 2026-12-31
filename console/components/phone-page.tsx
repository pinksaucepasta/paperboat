"use client"

import { useOwnerName } from "@/lib/api"
import type { Machine } from "@/lib/api"
import { phoneSystem, type PhoneMachine } from "@/lib/phones"
import { Detail } from "@/components/detail"
import { SendFilesButton } from "@/components/files/file-dialogs"
import { Transfers } from "@/components/files/transfers"
import { MachineTags } from "@/components/machine-tags"
import { SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { IpDetails, IpTip, LastSeenDetail } from "@/components/machine-address"
import { DangerZone, MachineTitle } from "@/components/machine-identity"
import { Button } from "@/components/button"
import { KeptPart } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"
import { useLastCount } from "@/lib/last-count"
import { phoneAddress } from "@/lib/machine-addresses"
import { UploadSimpleIcon } from "@phosphor-icons/react"

function Details({ children }: { children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title="Details" />
      <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">{children}</dl>
    </section>
  )
}

/** Which of the first three rows below this phone has and whether it may be removed, a bit each. */
const detailsKey = "phone:{machine}"
/** Whether the machine of the open page was a phone, before it is loaded. */
export const usePhoneBefore = () => useLastCount(detailsKey, undefined) !== undefined

const tips = { "Computer IP": <IpTip name="Computer IP" />, "App IP": <IpTip name="App IP" /> }

const copied = ["Computer IP", "App IP", "Machine ID"]

/** That page before the phone is known. */
export function LoadingPhone() {
  const has = useLastCount(detailsKey, undefined) ?? 14
  const rows = ["Name", "Owner", "Tags", "Computer IP", "App IP", "OS", "Model", "Version", "Added", "Last seen"]
  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-10 px-4 py-6 md:px-8 md:py-8" inert>
      <div className="flex flex-wrap items-start gap-4">
        <div className="flex min-w-0 flex-1 basis-60 flex-col gap-2">
          <TextSkeleton line="text-2xl" className="w-48" />
          <TextSkeleton className="w-16" />
        </div>
        <Button size="lg">
          <UploadSimpleIcon data-icon="inline-start" />
          Send files
        </Button>
      </div>
      <Details>
        {[...rows, "Machine ID"]
          .filter((label, index) => index < 2 || index > 4 || has & (1 << (index - 2)))
          .map((label) => (
            <Detail
              key={label}
              label={label}
              tip={tips[label as keyof typeof tips]}
              mono={label === "Version" || copied.includes(label)}
            >
              <TextSkeleton line={copied.includes(label) ? "my-1.5" : ""} className="w-32" />
            </Detail>
          ))}
      </Details>
      <KeptPart name="below" />
      {(has & 8) > 0 && <DangerZone machine={{ can_manage: true, app: {} } as Machine} />}
    </div>
  )
}

/**
 * A phone's page, laid out like a computer's Overview with only what applies to a phone: its name and icon (edited in
 * place) and tags,
 * Send files where a computer has New terminal, what it is and what waits for it, and removing it. A phone hosts
 * nothing, so it has no tabs.
 */
export function PhonePage({ phone }: { phone: PhoneMachine }) {
  const owner = useOwnerName(phone)
  const shown = {
    Tags: phone.tags?.length,
    "Computer IP": phone.assigned_ip,
    "App IP": phoneAddress(phone.assigned_ip),
    "Danger zone": phone.can_manage,
  }
  useLastCount(
    detailsKey,
    Object.values(shown).reduce<number>((sum, value, bit) => sum + (value ? 1 << bit : 0), 0),
  )
  return (
    <div className="mx-auto flex w-full max-w-6xl flex-col gap-10 px-4 py-6 md:px-8 md:py-8">
      <div className="flex flex-wrap items-start gap-4">
        <div className="flex min-w-0 flex-1 basis-60 flex-col gap-2">
          <MachineTitle machine={phone} />
          <MachineTags machine={phone} />
        </div>
        <SendFilesButton phone={phone} />
      </div>
      <Details>
        <Detail label="Name">{phone.alias}</Detail>
        {owner && <Detail label="Owner">{owner}</Detail>}
        {phone.tags && phone.tags.length > 0 && <Detail label="Tags">{phone.tags.join(", ")}</Detail>}
        <IpDetails machine={phone} />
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
        <LastSeenDetail machine={phone} />
        <Detail label="Machine ID" mono copy={phone.id}>
          {phone.id}
        </Detail>
      </Details>
      <KeptPart name="below">
        <Transfers scope={phone.id} />
      </KeptPart>
      <DangerZone machine={phone} />
    </div>
  )
}
