import { layoutJson } from "@/lib/inspector/body"
import { allHeaderLines, headerOf } from "@/lib/inspector/capture"
import type { Capture } from "@/lib/inspector/feed"
import { formatBytes } from "@/lib/format"

export type Part = "response" | "request"

/** Two texts to show side by side, or the sentence that says it all; `note` is what the two texts can't say. */
export type Comparison = { before: string; after: string; json: boolean; note?: string } | { said: string }

const bodyOf = (record: Capture, part: Part) => ({
  text: record[`${part}_body`] ?? "",
  binary: record[`${part}_body_encoding`] === "base64",
  cut: record[`${part}_body_state`] === "truncated",
  bytes: record[`${part}_bytes`],
  type: headerOf(record[`${part}_headers`], "Content-Type").split(";")[0].trim().toLowerCase(),
  lost: record[`${part}_body_state`] === "unsupported" || (record[`${part}_bytes`] > 0 && !record[`${part}_body`]),
})

const laidOut = (text: string) => {
  try {
    JSON.parse(text)
    return layoutJson(text)?.text
  } catch {
    return undefined
  }
}

/** A replay's body against the one of the request it repeats. A cut body is never called the same. */
export function compareBodies(original: Capture, replay: Capture, part: Part): Comparison {
  const [a, b] = [bodyOf(original, part), bodyOf(replay, part)]
  if (part === "response" && !(original.response_status && replay.response_status))
    return {
      said: original.response_status
        ? "The replay got no answer."
        : replay.response_status
          ? "The first request got no answer."
          : "Neither got an answer.",
    }
  if (a.lost || b.lost)
    return {
      said: a.lost && b.lost ? "Neither body was kept." : `The ${a.lost ? "first" : "replay’s"} body wasn’t kept.`,
    }
  const cut = a.cut || b.cut
  const sizes = `${formatBytes(a.bytes)} and ${formatBytes(b.bytes)}`
  if (a.text === b.text && a.binary === b.binary) {
    if (cut) return { said: `What was kept is the same: the start of ${sizes}. The rest isn’t known.` }
    return { said: a.text ? "Same body." : "Neither has a body." }
  }
  if (a.binary || b.binary) return { said: `Binary, and not the same: ${sizes}.` }
  const note = cut ? "Only the start of a body this long was kept, so later changes don’t show." : undefined
  const [before, after] = [laidOut(a.text), laidOut(b.text)]
  if (before === undefined || after === undefined) return { before: a.text, after: b.text, json: false, note }
  if (before !== after) return { before, after, json: true, note }
  return {
    said: cut
      ? `What was kept is the same JSON, spaced differently: the start of ${sizes}. The rest isn’t known.`
      : "Same JSON, spaced differently.",
  }
}

export function compareHeaders(original: Capture, replay: Capture, part: Part) {
  const [a, b] = [original, replay].map((record) => record[`${part}_headers`])
  const [before, after] = [allHeaderLines(a), allHeaderLines(b)]
  const changed = [...new Set([...Object.keys(a ?? {}), ...Object.keys(b ?? {})])].filter(
    (name) => (a?.[name] ?? []).join("\n") !== (b?.[name] ?? []).join("\n"),
  ).length
  return {
    before: before.join("\n"),
    after: after.join("\n"),
    changed,
    cut: original.headers_truncated || replay.headers_truncated,
  }
}
