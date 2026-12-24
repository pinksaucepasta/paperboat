/** Every page meant to be found. Legal pages while a company fact is missing, and the 404 page, are left out (they are noindex). */
import type { APIRoute } from "astro"
import { features, useCases } from "../features"
import { compares } from "../compare-data"
import { legalDraft, legalPages } from "../legal-data"
import { posts } from "../blog"

export const paths = [
  "/",
  "/features/",
  ...features.map((item) => `/features/${item.slug}/`),
  ...useCases.map((item) => `/use-cases/${item.slug}/`),
  "/apps/",
  "/compare/",
  ...compares.map((item) => `/compare/${item.slug}/`),
  "/pricing/",
  "/security/",
  "/about/",
  "/mission/",
  "/careers/",
  "/brand/",
  "/contact/",
  "/docs/",
  "/docs/put-any-server-behind-paperboat/",
  "/docs/build-on-paperboat/",
  "/report-abuse/",
  "/use-cases/",
  "/blog/",
  ...(await posts()).map((post) => `/blog/${post.id}/`),
  ...(legalDraft ? [] : legalPages.map((page) => `/legal/${page.slug}/`)),
]

// lastmod only where the date is known for sure (Google ignores it once it proves wrong): the blog's posts.
const all = await posts()
const lastmod = new Map<string, Date>(all.map((post) => [`/blog/${post.id}/`, post.data.date]))
if (all[0]) lastmod.set("/blog/", all[0].data.date)

export const GET: APIRoute = ({ site }) => {
  const urls = paths
    .map((path) => {
      const date = lastmod.get(path)
      return `<url><loc>${new URL(path, site).href}</loc>${date ? `<lastmod>${date.toISOString().slice(0, 10)}</lastmod>` : ""}</url>`
    })
    .join("")
  return new Response(
    `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">${urls}</urlset>`,
    {
      headers: { "Content-Type": "application/xml" },
    },
  )
}
