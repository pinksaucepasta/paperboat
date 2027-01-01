import type { Metadata } from "next"
import { fontClasses } from "@/lib/fonts"
import { AppProviders } from "@/components/app-providers"
import { WatchStart } from "@/components/start-error"
import "./globals.css"

export const metadata: Metadata = {
  title: { default: "Paperboat Admin", template: "%s · Paperboat Admin" },
  robots: { index: false, follow: false },
}

export default function RootLayout({ children }: LayoutProps<"/">) {
  return (
    <html lang="en" suppressHydrationWarning className={`h-full antialiased ${fontClasses}`}>
      {/* The installation's public settings, before the app's own scripts read them. */}
      <head>
        <WatchStart />
        {/* eslint-disable-next-line @next/next/no-sync-scripts -- it must run before the app does */}
        <script src="/runtime-config.js" />
      </head>
      <body className="min-h-full">
        <AppProviders>{children}</AppProviders>
      </body>
    </html>
  )
}
