"use client"

import { accountCall, type FactorConfirmed, type FactorSetup } from "@/lib/accounts"
import type { ProofValue } from "@/components/proof-fields"
import { SecondFactorSetup as Setup } from "@/components/second-factor"

export const setupFactor = (proof: ProofValue) => accountCall<FactorSetup>("POST", "second-factor/setup", proof)

/** The set-up at the first sign-in and from the account page, which has the key already when it asked for the password. */
export function SecondFactorSetup({
  made,
  onDone,
  startAgain,
}: {
  made?: FactorSetup
  onDone: (confirmed: FactorConfirmed) => void
  startAgain?: () => void
}) {
  return (
    <Setup
      start={async () => {
        const { secret, otpauth_url: uri } = made ?? (await setupFactor({}))
        return { secret, uri }
      }}
      confirm={(code) => accountCall<FactorConfirmed>("POST", "second-factor/setup/confirm", { code })}
      onDone={onDone}
      startAgain={startAgain}
    />
  )
}
