import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import type { Capture } from "./feed"
import { harOf } from "./har"
import { captureMatcher, completions } from "./search"

// Read, not imported: the image build checks the types without the cli folder.
const shared = JSON.parse(
  readFileSync(new URL("../../../cli/cmd/pb/testdata/inspector_shared.json", import.meta.url), "utf8"),
)

const records = shared.records as unknown as Capture[]

// A time of day is the viewer's: bun test runs in UTC, like the fixture.
for (const { filter, ids } of shared.filters)
  test(`filter "${filter}"`, () => {
    const matches = captureMatcher(filter, Date.parse(shared.now))
    expect(records.filter(matches).map((record) => record.id)).toEqual(ids)
  })

test("words are literal", () => {
  expect(records.filter(captureMatcher("ho.ks", 0))).toEqual([])
})

test("HAR as pb writes it, without what signs in", () => {
  const har = JSON.stringify(harOf(records, "test"))
  expect(JSON.parse(har)).toEqual(shared.har)
  for (const secret of [
    "sk_live_1",
    "session=1",
    "v1=ab",
    "a=1",
    "k1",
    "pw@",
    "zz",
    "abc",
    "s1",
    "s2",
    "s3",
    "s4",
    "s5",
    "s6",
    "s7",
    "s8",
    "ss@",
  ])
    expect(har).not.toContain(secret)
  expect(JSON.stringify(harOf(records, "test", true))).toContain("sk_live_1")
})

test("completion goes on from what is typed", () => {
  const labels = (text: string) => completions(text, records).map((each) => each.label)
  expect(labels("")).toEqual(["status:", "method:", "path:", "header:", "after:", "before:"])
  expect(labels("billing st")).toEqual(["status:"])
  expect(completions("billing status:5", records)[0]).toEqual({
    value: "billing status:5xx ",
    label: "status:5xx",
    detail: "Failed",
  })
  expect(labels("header:x-k")).toEqual(["header:x-kind"])
  expect(labels("path:/api")).toEqual(["path:/api/health"])
  expect(labels("hello")).toEqual([])
})
