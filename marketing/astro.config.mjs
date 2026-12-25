import { defineConfig } from "astro/config"
import { loadEnv } from "vite"
import { statusUrl } from "./src/status-url.mjs"
import og from "./og.mjs"

// The site's own address (canonical links, the sitemap, share images) is configuration, like the API address.
// A build needs it; the dev server falls back to its own local address.
const { PAPERBOAT_SITE_URL, PAPERBOAT_STATUS_URL } = loadEnv(
  process.env.NODE_ENV ?? "production",
  process.cwd(),
  "PAPERBOAT_",
)
if (!PAPERBOAT_SITE_URL && !process.argv.includes("dev"))
  throw new Error("PAPERBOAT_SITE_URL is required (see marketing/.env.example)")

export default defineConfig({
  site: PAPERBOAT_SITE_URL ?? "http://localhost:4321",
  // The dev server would show its own error page for /pricing; the build keeps every address on its trailing slash.
  trailingSlash: process.argv.includes("dev") ? "ignore" : "always",
  // The status page is a separate Pages project; /status/ only points to it.
  redirects: statusUrl(PAPERBOAT_SITE_URL, PAPERBOAT_STATUS_URL)
    ? { "/status": statusUrl(PAPERBOAT_SITE_URL, PAPERBOAT_STATUS_URL) }
    : {},
  devToolbar: { enabled: false },
  integrations: [og()],
  // Lossless whitespace handling. Astro 7's default ("jsx") removes the line break between a line of text and
  // a link that starts the next line, which glues the two words together.
  compressHTML: true,
  build: { inlineStylesheets: "always" },
  // The brand package (../brand) is imported, not copied.
  vite: { server: { fs: { allow: [".."] } } },
})
