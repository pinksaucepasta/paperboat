import { getCollection } from "astro:content"

/** Every post, newest first. */
export const posts = async () =>
  (await getCollection("blog")).sort((a, b) => b.data.date.getTime() - a.data.date.getTime())

export const postDate = (date: Date) =>
  date.toLocaleDateString("en-GB", { day: "numeric", month: "long", year: "numeric", timeZone: "UTC" })
