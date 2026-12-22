import { expect, test } from "bun:test"
import { captureMatcher, curlOf, headerEdits, headerLines, publicUrl, visitorOf } from "./capture"
import type { Capture } from "./feed"

const record = (over: Partial<Capture> = {}): Capture => ({
  id: "c1",
  method: "POST",
  url: "http://app.example.test/hooks?a=1",
  url_truncated: false,
  request_headers: {
    "Content-Type": ["application/json"],
    "X-Forwarded-Proto": ["https"],
    "X-Forwarded-For": ["203.0.113.9, 10.0.0.1"],
    "X-Sign": ["it's"],
    "Accept-Encoding": ["gzip"],
  },
  response_headers: { "X-Trace": ["abc"] },
  headers_truncated: false,
  request_body: `{"event":"it's paid"}`,
  request_body_state: "complete",
  request_bytes: 21,
  response_body: "Thanks",
  response_body_state: "complete",
  response_bytes: 6,
  response_status: 200,
  error_code: "none",
  state: "complete",
  started_at: "2026-12-22T10:00:00Z",
  finished_at: "2026-12-22T10:00:01Z",
  ...over,
})

test("the address and visitor are the public ones", () => {
  expect(publicUrl(record())).toBe("https://app.example.test/hooks?a=1")
  expect(visitorOf(record())).toBe("203.0.113.9")
})

test("curl sends the same request and escapes quotes", () => {
  expect(curlOf(record())).toEqual({
    command: `curl \\
  -X 'POST' \\
  'https://app.example.test/hooks?a=1' \\
  -H 'Content-Type: application/json' \\
  -H 'X-Sign: it'\\''s' \\
  --data-raw '{"event":"it'\\''s paid"}'`,
  })
})

test("curl is refused when the body isn't there in full", () => {
  expect(curlOf(record({ request_body_state: "truncated" }))).toHaveProperty("refused")
  expect(curlOf(record({ request_body: "", request_body_state: "dropped" }))).toHaveProperty("refused")
  expect(curlOf(record({ request_body: "AAE=", request_body_encoding: "base64" }))).toHaveProperty("refused")
  expect(curlOf(record({ method: "GET", request_body: "", request_bytes: 0 }))).toHaveProperty("command")
})

test("search looks in the address, headers and bodies, literally", () => {
  for (const text of ["hooks?a", "x-trace: ABC", "paid", "thanks", "200", "203.0.113.9"])
    expect(captureMatcher(text)(record())).toBe(true)
  expect(captureMatcher("ho.ks")(record())).toBe(false)
})

test("header edits carry only what changed", () => {
  const { request_headers } = record()
  const lines = headerLines(request_headers)
  expect(lines).not.toContain("X-Forwarded")
  expect(headerEdits(request_headers, lines)).toEqual({})
  expect(headerEdits(request_headers, "content-type: text/plain\nX-New: 1\nX-New: 2\nAccept-Encoding: gzip")).toEqual({
    "Content-Type": ["text/plain"],
    "X-Sign": [],
    "X-New": ["1", "2"],
  })
  expect(() => headerEdits(request_headers, "nonsense")).toThrow("isn’t a header")
  expect(() => headerEdits(request_headers, "Host: elsewhere.example")).toThrow("can’t be changed")
})
