import { expect, test } from "bun:test"
import { returnTarget } from "@/hooks/use-return-focus"

const element = (isConnected = true, holds: unknown[] = []) =>
  ({ isConnected, contains: (other: unknown) => holds.includes(other) }) as unknown as HTMLElement
const at = (activeElement: Element | null) => ({ activeElement, body }) as unknown as Document

const body = element()
const field = element()
const opener = element()
const popup = element(true, [field])

test("closing a dialog puts the focus back on its opener", () => {
  expect(returnTarget(opener, popup, at(field))).toBe(opener)
  expect(returnTarget(opener, popup, at(body))).toBe(opener)
})

test("the focus stays with what took it while the dialog closed", () => {
  expect(returnTarget(opener, popup, at(element()))).toBe(false)
})

test("an opener that is gone, or none, leaves it to Base UI", () => {
  expect(returnTarget(element(false), popup, at(field))).toBe(true)
  expect(returnTarget(body, popup, at(field))).toBe(true)
  expect(returnTarget(null, popup, at(field))).toBe(true)
})
