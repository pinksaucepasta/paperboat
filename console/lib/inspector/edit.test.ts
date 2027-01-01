import { expect, test } from "bun:test"
import { compareBodies, compareHeaders } from "./compare"
import { draftOf, editOf, signatureOfEdit } from "./edit"
import type { Capture } from "./feed"
import { isSigned } from "./signature"

const at = Date.parse("2026-12-31T10:00:00Z")
const record = (over: Partial<Capture> = {}): Capture => ({
  id: "c1",
  method: "POST",
  url: "http://app.example.test/hooks?a=1",
  url_truncated: false,
  request_headers: { "Content-Type": ["application/json"], "Stripe-Signature": [`t=${at / 1000},v1=00`] },
  response_headers: { "Content-Type": ["application/json"], Date: ["1"] },
  headers_truncated: false,
  request_body: '{"id":12345678901234567890,"n":1}',
  request_body_state: "complete",
  request_bytes: 33,
  response_body: '{"ok":true}',
  response_body_state: "complete",
  response_bytes: 11,
  response_status: 200,
  error_code: "none",
  state: "complete",
  started_at: "2026-12-31T10:00:00Z",
  finished_at: "2026-12-31T10:00:01Z",
  ...over,
})

test("what wasn’t changed isn’t sent, and JSON goes out spaced as it came", async () => {
  const draft = draftOf(record())
  expect(draft.body).toBe('{\n  "id": 12345678901234567890,\n  "n": 1\n}')
  expect(await editOf(draft, "", at)).toBeUndefined()
  expect(await editOf({ ...draft, path: "/hooks?a=2", body: draft.body.replace("1\n", "2\n") }, "", at)).toEqual({
    path: "/hooks?a=2",
    body: '{"id":12345678901234567890,"n":2}',
  })
  expect(editOf({ ...draft, path: " " }, "", at)).rejects.toThrow("Write a path")
  // Half-typed JSON is sent as typed: a broken body may be the test.
  expect((await editOf({ ...draft, body: "{" }, "", at))?.body).toBe("{")
  expect(editOf({ ...draft, body: "x".repeat(50_000) }, "", at)).rejects.toThrow("48 KB")
})

test("an edit that breaks the signature says so and can be signed again", async () => {
  const draft = draftOf(record())
  expect(signatureOfEdit(draft, at)).toBeUndefined()
  expect(signatureOfEdit({ ...draft, path: "/other" }, at)).toBeUndefined()
  expect(signatureOfEdit(draft, at + 600_000)).toEqual({ scheme: "stripe", problem: "old" })
  const changed = { ...draft, body: "{}" }
  expect(signatureOfEdit(changed, at)).toEqual({ scheme: "stripe", problem: "changed" })
  expect(signatureOfEdit({ ...changed, headers: "Stripe-Signature: mine" }, at)).toBeUndefined()
  const edit = await editOf({ ...changed, sign: true }, "whsec_1", at)
  expect(await isSigned("stripe", edit!.headers!, new TextEncoder().encode("{}"), "whsec_1")).toBe(true)
  // Without a body of its own the edit signs the captured bytes, not the laid out ones.
  const again = await editOf({ ...draft, sign: true }, "whsec_1", at)
  expect(again?.body).toBeUndefined()
  expect(await isSigned("stripe", again!.headers!, new TextEncoder().encode(record().request_body), "whsec_1")).toBe(
    true,
  )
})

test("compare says what it can’t know", () => {
  const said = (a: Partial<Capture>, b: Partial<Capture>) => {
    const result = compareBodies(record(a), record(b), "response")
    return "said" in result ? result.said : result
  }
  expect(said({}, {})).toBe("Same body.")
  expect(said({}, { response_body: '{ "ok": true }' })).toBe("Same JSON, spaced differently.")
  expect(said({}, { response_body: '{"ok":false}' })).toEqual({
    before: '{\n  "ok": true\n}',
    after: '{\n  "ok": false\n}',
    json: true,
    note: undefined,
  })
  const cut = { response_body_state: "truncated", response_bytes: 90_000 }
  expect(said(cut, cut)).toContain("The rest isn’t known")
  expect(said(cut, { ...cut, response_body: '{ "ok": true }' })).toContain("The rest isn’t known")
  expect(said(cut, { ...cut, response_body: "other" })).toMatchObject({
    json: false,
    note: expect.stringContaining("start"),
  })
  expect(said({}, { response_body: undefined, response_body_state: "dropped" })).toBe("The replay’s body wasn’t kept.")
  expect(said({}, { response_body: "AA==", response_body_encoding: "base64" })).toContain("Binary")
  expect(said({ response_status: 0 }, {})).toBe("The first request got no answer.")
  expect(compareHeaders(record(), record({ response_headers: { Date: ["2"] } }), "response").changed).toBe(2)
})
