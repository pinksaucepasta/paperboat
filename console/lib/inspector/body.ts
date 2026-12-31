export const HEX_LIMIT = 4096

export const bytesOf = (base64: string) => Uint8Array.from(atob(base64), (c) => c.charCodeAt(0))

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

const jsonTokens = (source: string) => source.match(/"[^"\\]*(?:\\.[^"\\]*)*"|[{}[\],:]|[^\s{}[\],:"]+/g) ?? []
/** Deeper than this the indentation alone would outgrow the page; such a body is shown as captured. */
const MAX_DEPTH = 64
const MAX_LAID_OUT = 1_000_000

/** Valid JSON without the space between its values, which stay as they were written. */
export const compactJson = (source: string) => jsonTokens(source).join("")

/**
 * Valid JSON laid out two spaces a level. Every value stays as it was written, where parsing would round a long number;
 * nothing for JSON too deep to lay out. `values` counts what a tree of it would show.
 */
export function layoutJson(source: string): { text: string; values: number; exact: boolean } | undefined {
  const tokens = jsonTokens(source)
  const out: string[] = []
  let depth = 0
  let values = 0
  let size = 0
  let exact = true
  const put = (text: string) => {
    out.push(text)
    size += text.length
  }
  const line = () => put("\n" + "  ".repeat(depth))
  for (let i = 0; i < tokens.length; i++) {
    const token = tokens[i]
    if (token === "{" || token === "[") {
      values++
      if (tokens[i + 1] === "}" || tokens[i + 1] === "]") put(token + tokens[++i])
      else {
        put(token)
        depth++
        line()
      }
    } else if (token === "}" || token === "]") {
      depth--
      line()
      put(token)
    } else if (token === ",") {
      put(token)
      line()
    } else if (token === ":") put(": ")
    else {
      if (tokens[i + 1] !== ":") values++
      if (
        /^-?\d/.test(token) &&
        (token.replace(/e.*$/i, "").replace(/\D/g, "").length > 15 || !isFinite(Number(token)))
      )
        exact = false
      put(token)
    }
    if (depth > MAX_DEPTH || size > MAX_LAID_OUT) return undefined
  }
  return { text: out.join(""), values, exact }
}

/** How many values a parsed JSON has; fewer than its text when a name was given twice. */
function countValues(root: unknown) {
  let count = 0
  const left = [root]
  while (left.length) {
    const value = left.pop()
    count++
    if (value && typeof value === "object") for (const each of Object.values(value)) left.push(each)
  }
  return count
}

/** More than this in a tree would freeze the page; the same JSON is then shown as text, which draws only what is in view. */
const MAX_TREE = 4_000

/** A body by its type: read text, a form's fields or an image; `problem` says why it isn't what its type claims.
 *  `tree` is JSON to fold, only when a tree of it shows exactly what was sent. */
export type BodyView = {
  text?: string
  tree?: object
  fields?: [string, string][]
  image?: string
  problem?: string
}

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
      const parsed: unknown = JSON.parse(text)
      const laidOut = layoutJson(text)
      if (!laidOut) return {}
      const tree =
        parsed !== null && typeof parsed === "object" && laidOut.exact && laidOut.values <= MAX_TREE
          ? countValues(parsed) === laidOut.values && parsed
          : false
      return { text: laidOut.text, ...(tree && { tree }) }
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
      const shown = "  ".repeat(Math.min(depth, MAX_DEPTH)) + line
      if (/^<[^!?/]/.test(line) && !/\/>$/.test(line) && !/<\//.test(line)) depth++
      return shown
    })
    .join("\n")
}
