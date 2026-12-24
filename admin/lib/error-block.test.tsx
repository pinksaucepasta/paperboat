import { expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { ErrorBlock } from "@/components/error-block"
import { ApiError } from "@/lib/api"

const reference = "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64"
const shownReference = (error: Error) =>
  /data-error-reference[^>]*>([^<]*)</.exec(
    renderToStaticMarkup(<ErrorBlock what="x" error={error} retry={() => {}} />),
  )?.[1]

test("the reference an error block shows is the one its event is tagged with", () => {
  expect(shownReference(new ApiError(500, "x", "m", undefined, undefined, { reference }))).toBe(reference)
  // A 500 whose answer carried no reference is reported from here, so the minted reference is shown (it was shown nowhere before).
  expect(shownReference(new ApiError(500, "x", "m"))).toMatch(/^support_[0-9a-f]{8}-[0-9a-f]{4}-4/)
  // A 4xx or an unreachable panel server is not reported, so there is nothing to find and nothing is shown.
  expect(shownReference(new ApiError(404, "x", "m"))).toBeUndefined()
  expect(shownReference(new ApiError(0, "network", "m"))).toBeUndefined()
})
