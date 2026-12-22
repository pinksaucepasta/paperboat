export const HEX_LIMIT = 4096

const bytesOf = (base64: string) => Uint8Array.from(atob(base64), (c) => c.charCodeAt(0))

/** Bytes of a body the machine sent base64-labelled (`*_body_encoding`), else the text as is. */
export function bodyText(text: string, encoding?: string): { shown: string; note?: string } {
  if (encoding !== "base64") return { shown: text }
  const bytes = bytesOf(text)
  const rows: string[] = []
  for (let i = 0; i < Math.min(bytes.length, HEX_LIMIT); i += 16) {
    const row = Array.from(bytes.subarray(i, i + 16))
    const hex = row
      .map((b) => b.toString(16).padStart(2, "0"))
      .join(" ")
      .padEnd(47)
    const ascii = row.map((b) => (b >= 32 && b < 127 ? String.fromCharCode(b) : ".")).join("")
    rows.push(`${i.toString(16).padStart(8, "0")}  ${hex}  ${ascii}`)
  }
  const cut = bytes.length > HEX_LIMIT ? `, first ${HEX_LIMIT} shown` : ""
  return { shown: rows.join("\n"), note: `Binary or non-UTF-8 body, ${bytes.length} bytes${cut}, as captured.` }
}

/** A body by its type: read text, a form's fields or an image; `problem` says why it isn't what its type claims. */
export type BodyView = { text?: string; fields?: [string, string][]; image?: string; problem?: string }

/** How a body reads best for its Content-Type, or nothing when that is the body as captured. */
export function bodyView(text: string, encoding: string | undefined, contentType: string, complete: boolean): BodyView {
  const type = contentType.split(";")[0].trim().toLowerCase()
  if (/^image\/(png|jpe?g|gif|webp|avif|bmp|svg\+xml|x-icon|vnd\.microsoft\.icon)$/.test(type)) {
    if (!complete) return {}
    // As an <img> source an SVG runs no script and loads nothing.
    return {
      image:
        encoding === "base64"
          ? `data:${type};base64,${text}`
          : `data:${type};charset=utf-8,${encodeURIComponent(text)}`,
    }
  }
  if (encoding === "base64") return {}
  const declared = type === "application/json" || type.endsWith("+json")
  if (declared || /^\s*[[{]/.test(text)) {
    try {
      const pretty = JSON.stringify(JSON.parse(text), null, 2)
      return pretty === text ? {} : { text: pretty }
    } catch (error) {
      return declared && complete
        ? { problem: `Not valid JSON: ${error instanceof Error ? error.message : "it can’t be read"}` }
        : {}
    }
  }
  if (type === "application/x-www-form-urlencoded") return { fields: [...new URLSearchParams(text)] }
  if (type === "application/xml" || type === "text/xml" || type.endsWith("+xml")) return { text: indentXml(text) }
  return {}
}

/** XML with one element per line, indented by depth. */
function indentXml(text: string) {
  let depth = 0
  return text
    .trim()
    .replace(/>\s*</g, ">\n<")
    .split("\n")
    .map((line) => {
      if (/^<\//.test(line)) depth = Math.max(0, depth - 1)
      const shown = "  ".repeat(depth) + line
      if (/^<[^!?/]/.test(line) && !/\/>$/.test(line) && !/<\//.test(line)) depth++
      return shown
    })
    .join("\n")
}
