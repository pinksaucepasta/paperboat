import type { Metadata } from "next"
import { Figtree } from "next/font/google"
import localFont from "next/font/local"
import { cn } from "@/lib/utils"
import { Providers } from "@/components/providers"
import "./globals.css"

// Why the fonts' own heights are replaced: fonts.css.
const sans = localFont({
  src: "../node_modules/@fontsource-variable/geist/files/geist-latin-wght-normal.woff2",
  weight: "100 900",
  variable: "--font-geist-latin",
  adjustFontFallback: false,
  declarations: [
    { prop: "ascent-override", value: "96.5%" },
    { prop: "descent-override", value: "24.5%" },
    { prop: "line-gap-override", value: "0%" },
  ],
})
const mono = localFont({
  src: "../node_modules/@fontsource-variable/jetbrains-mono/files/jetbrains-mono-latin-wght-normal.woff2",
  weight: "100 800",
  variable: "--font-mono-latin",
  adjustFontFallback: false,
  declarations: [
    { prop: "ascent-override", value: "96.5%" },
    { prop: "descent-override", value: "25.5%" },
    { prop: "line-gap-override", value: "0%" },
  ],
})
const heading = Figtree({ subsets: ["latin"], variable: "--font-heading" })

export const metadata: Metadata = {
  title: { default: "Paperboat Admin", template: "%s · Paperboat Admin" },
  robots: { index: false, follow: false },
}

export default function RootLayout({ children }: LayoutProps<"/">) {
  return (
    <html lang="en" suppressHydrationWarning className={cn("h-full antialiased", sans.variable, mono.variable, heading.variable)}>
      {/* The installation's public settings, before the app's own scripts read them. */}
      <head>
        {/* eslint-disable-next-line @next/next/no-sync-scripts -- it must run before the app does */}
        <script src="/runtime-config.js" />
      </head>
      <body className="min-h-full">
        <Providers>{children}</Providers>
      </body>
    </html>
  )
}
