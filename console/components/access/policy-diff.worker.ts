// Comparing two 256 KB policies that differ almost everywhere takes seconds, so it never runs on the page's thread.
import { parseDiffFromFile } from "@pierre/diffs"

addEventListener("message", ({ data }: MessageEvent<{ before: string; after: string }>) => {
  const file = (contents: string) => ({ name: "policy.jsonc", contents })
  postMessage(parseDiffFromFile(file(data.before), file(data.after)))
})
