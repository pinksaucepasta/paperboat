// Comparing two 256 KB texts that differ almost everywhere takes seconds, so it never runs on the page's thread.
import { parseDiffFromFile } from "@pierre/diffs"

addEventListener("message", ({ data }: MessageEvent<{ before: string; after: string; lang: string }>) => {
  const file = (contents: string) => ({ name: "text", lang: data.lang, contents })
  postMessage(parseDiffFromFile(file(data.before), file(data.after)))
})
