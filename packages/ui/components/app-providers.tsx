"use client"

import { QueryClient, QueryClientProvider, type MutationCache } from "@tanstack/react-query"
import { ThemeProvider } from "next-themes"
import { useEffect, useState } from "react"
import { Toaster } from "@/components/ui/sonner"
import { TooltipProvider } from "@/components/ui/tooltip"
import { worthRetrying } from "@/lib/api-error"
import { watchAppVersion } from "@/lib/app-version"
import { useHydrated } from "@/lib/use-hydrated"

/** What every page stands in: the theme, the query client, tooltips and toasts. */
export function AppProviders({ mutations, children }: { mutations?: () => MutationCache; children: React.ReactNode }) {
  useEffect(() => watchAppVersion(), [])
  const [client] = useState(
    () =>
      new QueryClient({
        mutationCache: mutations?.(),
        defaultOptions: { queries: { staleTime: 10_000, retry: worthRetrying } },
      }),
  )
  const hydrated = useHydrated()
  return (
    <ThemeProvider attribute="class" defaultTheme="system" enableSystem disableTransitionOnChange>
      <QueryClientProvider client={client}>
        <TooltipProvider>
          {/* No button looks ready before it works (globals.css, data-waiting). */}
          {!hydrated && <span hidden data-waiting />}
          {children}
          <Toaster position="bottom-center" />
        </TooltipProvider>
      </QueryClientProvider>
    </ThemeProvider>
  )
}
