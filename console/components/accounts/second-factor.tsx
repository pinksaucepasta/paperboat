"use client"

import { accountCall, type FactorConfirmed, type FactorSetup } from "@/lib/accounts"
import { SecondFactorSetup as Setup } from "@/components/second-factor"

/** The set-up at the first sign-in and from the account page. */
export function SecondFactorSetup({
  onDone,
  startAgain,
}: {
  onDone: (confirmed: FactorConfirmed) => void
  startAgain?: () => void
}) {
  return (
    <Setup
      start={async () => {
        const { secret, otpauth_url: uri } = await accountCall<FactorSetup>("POST", "second-factor/setup")
        return { secret, uri }
      }}
      confirm={(code) => accountCall<FactorConfirmed>("POST", "second-factor/setup/confirm", { code })}
      onDone={onDone}
      startAgain={startAgain}
    />
  )
}
