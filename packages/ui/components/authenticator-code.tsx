"use client"

import { useEffect, useState } from "react"
import { CopyRow } from "@/components/copy-button"
import { Skeleton } from "@/components/ui/skeleton"
import { orReload } from "@/lib/load-later"

const loadQRCode = orReload(() => import("qrcode"))

/** What an authenticator app needs: a code to scan, and the key to type where it can't; their places until they are made. */
export function AuthenticatorCode({ secret, uri }: { secret?: string; uri?: string }) {
  const [qr, setQr] = useState<string>()
  useEffect(() => {
    if (!uri) return
    // Loaded with the first code shown, not with every page that can show one.
    loadQRCode()
      .then((QRCode) => QRCode.toDataURL(uri, { margin: 1, width: 192 }))
      .then(setQr, () => setQr(undefined))
  }, [uri])
  return (
    <div className="flex flex-col gap-3" data-mfa-enroll>
      {!qr ? (
        <Skeleton className="size-48 self-center rounded-lg" />
      ) : (
        // eslint-disable-next-line @next/next/no-img-element -- a generated data: URL, nothing to optimise
        <img
          src={qr}
          alt="Code for your authenticator app"
          width={192}
          height={192}
          className="self-center rounded-lg bg-white p-1"
        />
      )}
      {/* The key has 32 characters: one line of them fits a 360 px phone only in this size. */}
      {secret ? (
        <CopyRow
          value={secret}
          title={secret}
          className="h-9 gap-2 rounded-lg bg-muted font-mono text-xs max-sm:gap-1.5 max-sm:pr-1.5 max-sm:pl-2 max-sm:text-[11px]"
        />
      ) : (
        <Skeleton className="h-9 rounded-lg" />
      )}
    </div>
  )
}
