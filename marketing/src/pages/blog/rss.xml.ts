/** The blog as RSS 2.0, newest first, for feed readers and faster discovery of new posts. */
import type { APIRoute } from "astro"
import { posts } from "../../blog"

const escape = (text: string) => text.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")

export const GET: APIRoute = async ({ site }) => {
  const all = await posts()
  const items = all
    .map((post) => {
      const link = new URL(`/blog/${post.id}/`, site).href
      return `<item><title>${escape(post.data.title)}</title><link>${link}</link><guid>${link}</guid><pubDate>${post.data.date.toUTCString()}</pubDate><description>${escape(post.data.description)}</description></item>`
    })
    .join("")
  const blog = new URL("/blog/", site).href
  const self = new URL("/blog/rss.xml", site).href
  const body = `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom"><channel><title>Paperboat blog</title><link>${blog}</link><atom:link href="${self}" rel="self" type="application/rss+xml"/><description>News from the Paperboat team.</description><language>en</language>${all[0] ? `<lastBuildDate>${all[0].data.date.toUTCString()}</lastBuildDate>` : ""}${items}</channel></rss>`
  return new Response(body, { headers: { "Content-Type": "application/rss+xml" } })
}
