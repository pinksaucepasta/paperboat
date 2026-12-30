import { expect, test } from "bun:test"
import { headerEdits, headerLines, publicUrl, visitorOf, withReplays } from "./capture"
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

test("a replay stands above the request it repeats, also a replay of a replay", () => {
  const list = [
    record({ id: "again", replay_of: "replay" }),
    record({ id: "newer" }),
    record({ id: "replay", replay_of: "first" }),
    record({ id: "orphan", replay_of: "gone" }),
    record({ id: "first" }),
  ]
  expect(withReplays(list).map((each) => `${each.original ? "-" : ""}${each.record.id}`)).toEqual([
    "newer",
    "orphan",
    "-again",
    "-replay",
    "first",
  ])
  // Records that name each other can't come from a machine, and still end.
  expect(withReplays([record({ id: "a", replay_of: "b" }), record({ id: "b", replay_of: "a" })]).length).toBeLessThan(3)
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
