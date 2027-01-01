"use client"

import { QueryClient, QueryClientProvider, type MutationCache } from "@tanstack/react-query"
import { ThemeProvider } from "next-themes"
import { useEffect, useState } from "react"
import { StartError } from "@/components/start-error"
import { Toaster } from "@/components/ui/sonner"
import { TooltipProvider } from "@/components/ui/tooltip"
import { worthRetrying } from "@/lib/api-error"
import { watchAppVersion } from "@/lib/app-version"
import { useHydrated } from "@/lib/use-hydrated"

/** The keyboard's half of the rule in globals.css (data-waiting): focus does not stay on a button that does not work yet. */
const noFocusYet = `addEventListener("focusin",function(e){if(e.target.matches("body:has([data-waiting]) button,.shell-delay[data-html] button"))e.target.blur()})`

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
          {!hydrated && <script data-waiting dangerouslySetInnerHTML={{ __html: noFocusYet }} />}
          {children}
          <StartError />
          <Toaster position="bottom-center" />
        </TooltipProvider>
      </QueryClientProvider>
    </ThemeProvider>
  )
}
