"use client"

import QRCode from "qrcode"
import { useEffect, useState } from "react"
import { CommandBlock } from "@/components/command-block"

/** What an authenticator app needs: a code to scan, and the key to type where it can't. */
export function AuthenticatorCode({ enrollment }: { enrollment: { secret: string; otpauth_uri: string } }) {
  const [qr, setQr] = useState<string>()
  useEffect(() => {
    QRCode.toDataURL(enrollment.otpauth_uri, { margin: 1, width: 192 }).then(setQr, () => setQr(undefined))
  }, [enrollment])
  return (
    <div className="flex flex-col gap-3" data-mfa-enroll>
      {qr && (
        // eslint-disable-next-line @next/next/no-img-element -- a generated data: URL, nothing to optimise
        <img src={qr} alt="Code for your authenticator app" width={192} height={192} className="self-center rounded-lg bg-white p-1" />
      )}
      <CommandBlock command={enrollment.secret} label="Copy the key" wrap />
    </div>
  )
}
