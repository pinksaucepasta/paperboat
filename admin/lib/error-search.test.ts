import { expect, test } from "bun:test"
import { referenceIn, requestIn } from "@/lib/error-search"

test("a reference is found in whatever was pasted around it", () => {
  const reference = "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64"
  expect(referenceIn(` Something went wrong (${reference}).`)).toBe(reference)
  expect(referenceIn("support_0b7c3a52")).toBeUndefined()
  expect(requestIn("Request request_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64")).toBe(
    "request_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64",
  )
  expect(requestIn(" 0b7c3a52-9d1e:retry.2 ")).toBe("0b7c3a52-9d1e:retry.2")
  expect(requestIn(reference)).toBeUndefined()
  expect(requestIn("it does not work")).toBeUndefined()
})
