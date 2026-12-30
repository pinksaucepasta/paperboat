import { headerOf, publicUrl } from "@/lib/inspector/capture"
import type { Capture } from "@/lib/inspector/feed"

/*
 * Captures as HAR 1.2, the same file `pb tunnel inspect --har` writes (cli/cmd/pb/inspect_har.go; both are held to
 * cli/cmd/pb/testdata/inspector_shared.json).
 */

const secretHeader = /authorization|cookie|signature|token|secret|passw|api[-_]?key/i
const secretParameter = /token|passw|secret|signature|(^|[^a-z])sig$|key$|(^|[^a-z])key[^a-z]/i

const decoded = (text: string) => {
  try {
    return decodeURIComponent(text)
  } catch {
    return text
  }
}

/** Whether a parameter is a secret, or an address that has one. */
const isSecret = (name: string, value: string): boolean => {
  const inner = decoded(value)
  return secretParameter.test(decoded(name)) || (inner !== value && withoutSecrets(inner) !== inner)
}

/** Takes the values of tokens, passwords, secrets and keys, and a sign-in before the host, out of the addresses in a text. */
export const withoutSecrets = (text: string): string =>
  text
    .replace(/:\/\/[^/?#\s]*@/g, "://")
    .replace(/([?&#])([^=&#\s]+)=([^&#\s]*)/g, (all, lead: string, name: string, value: string) =>
      isSecret(name, value) ? `${lead}${name}=removed` : all,
    )

const bodyComment = (state: string, bytes: number, text?: string) => {
  if (state === "truncated" && text) return "Only the start of the body was kept."
  return bytes > 0 && !text ? "The body was not kept." : undefined
}

function entryOf(record: Capture, secrets: boolean) {
  const clean = secrets ? (text: string) => text : withoutSecrets
  const headersOf = (headers: Capture["request_headers"]) =>
    Object.keys(headers ?? {})
      .sort()
      .filter((name) => secrets || !secretHeader.test(name))
      .flatMap((name) => headers![name].map((value) => ({ name, value: clean(value) })))
  const url = clean(publicUrl(record))
  const [start, end] = [Date.parse(record.started_at), Date.parse(record.finished_at)]
  const answered = record.responded_at ? Date.parse(record.responded_at) : end
  const query = url.split("#")[0].split("?").slice(1).join("?")
  const base64 = (encoding?: string) => encoding === "base64"
  return {
    startedDateTime: record.started_at,
    time: end - start,
    request: {
      method: record.method,
      url,
      httpVersion: "HTTP/1.1",
      cookies: [],
      headers: headersOf(record.request_headers),
      queryString: [...new URLSearchParams(query)].map(([name, value]) => ({ name, value })),
      ...(record.request_bytes > 0 && {
        postData: {
          mimeType: headerOf(record.request_headers, "Content-Type"),
          text: record.request_body ?? "",
          // HAR has no place for a binary request body; an underscore marks what it doesn't define.
          _encoding: base64(record.request_body_encoding) ? "base64" : undefined,
          comment: bodyComment(record.request_body_state, record.request_bytes, record.request_body),
        },
      }),
      headersSize: -1,
      bodySize: record.request_bytes,
    },
    response: {
      status: record.response_status,
      statusText: "",
      httpVersion: "HTTP/1.1",
      cookies: [],
      headers: headersOf(record.response_headers),
      content: {
        size: record.response_bytes,
        mimeType: headerOf(record.response_headers, "Content-Type"),
        text: record.response_body || undefined,
        encoding: base64(record.response_body_encoding) ? "base64" : undefined,
        comment: bodyComment(record.response_body_state, record.response_bytes, record.response_body),
      },
      redirectURL: clean(headerOf(record.response_headers, "Location")),
      headersSize: -1,
      bodySize: record.response_bytes,
    },
    cache: {},
    timings: { send: 0, wait: answered - start, receive: end - answered },
    comment: record.response_status ? undefined : `No answer: ${record.error_code || "unknown"}`,
  }
}

/** The captures as one HAR file, oldest first. `secrets` leaves in what is otherwise removed. */
export const harOf = (records: Capture[], version: string, secrets = false) => ({
  log: {
    version: "1.2",
    creator: { name: "Paperboat", version },
    entries: [...records]
      .sort((a, b) => Date.parse(a.started_at) - Date.parse(b.started_at))
      .map((record) => entryOf(record, secrets)),
    comment: secrets
      ? undefined
      : "Sign-in, cookie and signature headers and secrets in addresses were removed. Bodies are as captured.",
  },
})
