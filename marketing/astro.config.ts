// The website's build. Every setting is described in .env.example.
import { defineConfig } from "astro/config"
import { loadEnv } from "vite"
import { statusUrl } from "./src/status-url"
import og from "./tools/og.mjs"

const env = loadEnv(process.env.NODE_ENV ?? "production", process.cwd(), "PAPERBOAT_")
const dev = process.argv.includes("dev")

// The site's own address (canonical links, the sitemap, share images) is configuration, like the API address.
// A build needs it; the dev server falls back to its own local address.
const siteUrl = env.PAPERBOAT_SITE_URL
if (!siteUrl && !dev) throw new Error("PAPERBOAT_SITE_URL is required (see marketing/.env.example)")

// The status page is its own Worker; /status/ only points to it.
const status = statusUrl(siteUrl, env.PAPERBOAT_STATUS_URL)

export default defineConfig({
  site: siteUrl ?? "http://localhost:4321",
  // The dev server would show its own error page for /pricing; the build keeps every address on its trailing slash.
  trailingSlash: dev ? "ignore" : "always",
  redirects: status ? { "/status": status } : {},
  devToolbar: { enabled: false },
  // Share images and llms.txt, after the build.
  integrations: [og()],
  // Lossless whitespace handling. Astro 7's default ("jsx") removes the line break between a line of text and
  // a link that starts the next line, which glues the two words together.
  compressHTML: true,
  build: { inlineStylesheets: "always" },
  // The brand package (../brand) is imported, not copied.
  vite: { server: { fs: { allow: [".."] } } },
})
