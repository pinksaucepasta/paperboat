import { defineCollection } from "astro:content"
import { glob } from "astro/loaders"
import { z } from "astro/zod"

/** Blog posts: one Markdown file each in src/blog/, served at /blog/<file name>/. */
const blog = defineCollection({
  loader: glob({ pattern: "*.md", base: "./src/blog" }),
  schema: z.object({
    title: z.string(),
    // Shown on the blog list and in search and share previews.
    description: z.string().min(70).max(125),
    date: z.coerce.date(),
    author: z.string().default("Pujan Modha"),
    authorUrl: z.string().url().default("https://pujan.pm"),
  }),
})

export const collections = { blog }
