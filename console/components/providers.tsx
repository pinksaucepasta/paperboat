"use client"

import { useEffect } from "react"
import { mutationsThatSpeakUp } from "@/lib/left-behind"
import { AppProviders } from "@/components/app-providers"
import { MaintenanceCover } from "@/components/maintenance"
import { errorToast } from "@/components/error-reference"

const speakingUp = () => mutationsThatSpeakUp((error) => errorToast("Your last action didn’t go through", error))

export function Providers({ children }: { children: React.ReactNode }) {
  useEffect(() => {
    // The server writes dates in this zone (lib/server/prefetch.ts), so first paint matches the browser.
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
    if (!document.cookie.includes(`pb-tz=${encodeURIComponent(zone)}`)) {
      const secure = location.protocol === "https:" ? "; Secure" : ""
      document.cookie = `pb-tz=${encodeURIComponent(zone)}; Path=/; Max-Age=31536000; SameSite=Lax${secure}`
    }
  }, [])
  return (
    <AppProviders mutations={speakingUp}>
      {children}
      <MaintenanceCover />
    </AppProviders>
  )
}
