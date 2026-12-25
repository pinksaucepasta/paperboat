"use client"

import { QueryClient, QueryClientProvider, type MutationCache } from "@tanstack/react-query"
import { ThemeProvider } from "next-themes"
import { useState } from "react"
import { Toaster } from "@/components/ui/sonner"
import { TooltipProvider } from "@/components/ui/tooltip"
import { worthRetrying } from "@/lib/api-error"

/** What every page stands in: the theme, the query client, tooltips and toasts. */
export function AppProviders({ mutations, children }: { mutations?: () => MutationCache; children: React.ReactNode }) {
  const [client] = useState(
    () =>
      new QueryClient({
        mutationCache: mutations?.(),
        defaultOptions: { queries: { staleTime: 10_000, retry: worthRetrying } },
      }),
  )
  return (
    <ThemeProvider attribute="class" defaultTheme="system" enableSystem disableTransitionOnChange>
      <QueryClientProvider client={client}>
        <TooltipProvider>
          {children}
          <Toaster position="bottom-center" />
        </TooltipProvider>
      </QueryClientProvider>
    </ThemeProvider>
  )
}
