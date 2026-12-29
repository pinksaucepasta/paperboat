"use client"

import { useOwnerName } from "@/lib/api"
import { phoneSystem, type PhoneMachine } from "@/lib/phones"
import { Detail } from "@/components/detail"
import { SendFilesButton } from "@/components/files/file-dialogs"
import { Transfers } from "@/components/files/transfers"
import { MachineTags } from "@/components/machine-tags"
import { SectionHeading } from "@/components/section"
import { Time } from "@/components/time"
import { IpDetails, LastSeenDetail } from "@/components/machine-address"
import { DangerZone, MachineTitle } from "@/components/machine-identity"

function Details({ children }: { children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading title="Details" />
      <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">{children}</dl>
    </section>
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
      <Transfers scope={phone.id} />
      <DangerZone machine={phone} />
    </div>
  )
}
