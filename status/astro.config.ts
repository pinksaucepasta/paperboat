// The status page's build: static files for the Worker (wrangler.jsonc). It has no build settings.
import { defineConfig } from "astro/config"

export default defineConfig({
  // Every address ends in a slash, as the Worker's static assets serve it.
  trailingSlash: "always",
  devToolbar: { enabled: false },
  compressHTML: true,
  build: { inlineStylesheets: "always" },
  // The brand package (../brand) is imported, not copied.
  vite: { server: { fs: { allow: [".."] } } },
})
