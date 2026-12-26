"use client"

import { useEffect, useRef, useState } from "react"
import { createPortal } from "react-dom"
import { lockVault } from "@/lib/envvault/crypto"

/** Signs out from a menu or from search: `signOut` starts it, `signOutForm` is rendered by the caller. */
export function useSignOut() {
  const form = useRef<HTMLFormElement>(null)
  // Signing out goes through WorkOS and takes a few seconds; say so at once instead of looking stuck.
  const [signingOut, setSigningOut] = useState(false)
  useEffect(() => {
    // Back from the sign-in page restores this page from the back-forward cache: drop the screen.
    const restored = (event: PageTransitionEvent) => event.persisted && setSigningOut(false)
    window.addEventListener("pageshow", restored)
    return () => window.removeEventListener("pageshow", restored)
  }, [])
  return {
    signOut: () => {
      setSigningOut(true)
      form.current?.requestSubmit()
    },
    signOutForm: (
      <>
        <form ref={form} action="/auth/sign-out" method="post" onSubmit={lockVault} hidden />
        {signingOut &&
          createPortal(
            <div className="fixed inset-0 z-50 grid place-items-center bg-background text-sm text-muted-foreground">
              Signing out…
            </div>,
            document.body,
          )}
      </>
    ),
  }
}
