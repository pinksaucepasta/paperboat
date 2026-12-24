import { Figtree } from "next/font/google"
import localFont from "next/font/local"
import { cn } from "@/lib/utils"

// Why the fonts' own heights are replaced: styles/fonts.css.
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

/** The classes of `<html>` that make the three fonts known to the styles. */
export const fontClasses = cn(sans.variable, mono.variable, heading.variable)
