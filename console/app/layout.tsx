import type { Metadata } from "next"
import { fontClasses } from "@/lib/fonts"
import { Providers } from "@/components/providers"
import { WatchStart } from "@/components/start-error"
import "./globals.css"

export const metadata: Metadata = {
  title: { default: "Paperboat", template: "%s · Paperboat" },
}

export default function RootLayout({ children }: LayoutProps<"/">) {
  return (
    <html lang="en" suppressHydrationWarning className={`h-full antialiased ${fontClasses}`}>
      {/* The installation's public settings, before the app's own scripts read them. */}
      <head>
        <WatchStart />
        {/* eslint-disable-next-line @next/next/no-sync-scripts -- it must run before the app does */}
        <script src="/runtime-config.js" />
        {/* Before anything is painted: the vault is open in this browser (lib/envvault/crypto.ts), so no page asks for its password. */}
        <script
          dangerouslySetInnerHTML={{
            __html: 'try{if(localStorage.getItem("pb-vault"))document.documentElement.dataset.vault="open"}catch(e){}',
          }}
        />
      </head>
      <body className="min-h-full">
        <Providers>{children}</Providers>
      </body>
    </html>
  )
}
