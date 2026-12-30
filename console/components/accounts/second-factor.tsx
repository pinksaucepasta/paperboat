"use client"

import { accountCall, type FactorSetup, type RecoveryCodes } from "@/lib/accounts"
import { SecondFactorSetup as Setup } from "@/components/second-factor"

/** The set-up at the first sign-in and from the account page. */
export function SecondFactorSetup({ onDone }: { onDone: () => void }) {
  return (
    <Setup
      start={async () => {
        const { secret, otpauth_url: uri } = await accountCall<FactorSetup>("POST", "second-factor/setup")
        return { secret, uri }
      }}
      confirm={(code) => accountCall<RecoveryCodes>("POST", "second-factor/setup/confirm", { code })}
      onDone={onDone}
    />
  )
}
