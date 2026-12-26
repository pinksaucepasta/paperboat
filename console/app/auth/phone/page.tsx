import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { connection } from "next/server"
import QRCode from "qrcode"
import { Suspense } from "react"
import { BrandScreen, brandPrimary } from "@/components/brand-screen"
import { Button } from "@/components/button"
import { consoleOrigin, controlPlaneFetch } from "@/lib/server/control-plane"

export const metadata: Metadata = { title: "Paperboat on your phone" }

/**
 * A self-hosted server's address for the Paperboat app: a QR code a phone's camera opens, and on the phone a button
 * that hands the address to the app, which shows it and asks before using it. Public: it says only the address
 * every client reads from /v1/client-configuration.
 */
export default function PhonePage() {
  return (
    <BrandScreen>
      <Suspense>
        <Phone />
      </Suspense>
    </BrandScreen>
  )
}

async function Phone() {
  await connection()
  const response = await controlPlaneFetch("/v1/client-configuration")
  if (!response.ok) throw new Error(`client-configuration answered ${response.status}`)
  const { data } = (await response.json()) as { data?: { issuer?: string; features?: string[] } }
  // Only a server with its own accounts is one the app has to be told about.
  if (!data?.issuer || !data.features?.includes("own_accounts")) notFound()
  const qr = await QRCode.toDataURL(`${consoleOrigin()}/auth/phone`, { margin: 4, width: 512 })
  return (
    <div className="flex flex-col items-center gap-4 text-center">
      <h1 className="font-heading text-[clamp(1.75rem,4vw,2.5rem)] leading-[1.1] font-semibold tracking-[-0.03em]">
        Paperboat on your phone
      </h1>
      <p className="max-w-md text-base text-white/75">
        Install the Paperboat app. Then scan this with your phone’s camera and choose Open in the app.
      </p>
      {/* A data URL made here, nothing to optimise. */}
      {/* eslint-disable-next-line @next/next/no-img-element */}
      <img src={qr} alt="QR code of this page" className="size-56 rounded-lg bg-white" />
      <code className="max-w-full truncate rounded-md bg-white/10 px-2 py-1 text-sm text-white/85" title={data.issuer}>
        {data.issuer}
      </code>
      <Button
        size="lg"
        className={brandPrimary}
        render={<a href={`paperboat://server?address=${encodeURIComponent(data.issuer)}`} />}
        nativeButton={false}
      >
        Open in the app
      </Button>
    </div>
  )
}
