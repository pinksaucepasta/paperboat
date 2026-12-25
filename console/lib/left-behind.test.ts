import { expect, test } from "bun:test"
import { MutationObserver, QueryClient } from "@tanstack/react-query"
import { mutationsThatSpeakUp, outlivingThePage } from "@/lib/left-behind"

test("small writes outlive the page; an upload, or more than browsers allow at once, does not", async () => {
  const kept: (boolean | undefined)[] = []
  let answer = () => {}
  const answered = new Promise<void>((done) => (answer = done))
  const write = (body?: BodyInit) =>
    outlivingThePage({ method: "POST", body }, (init) => {
      kept.push(init.keepalive)
      return answered
    })
  const writes = [write(), write("a"), write("x".repeat(15_000)), write("x".repeat(5_000)), write(new Blob(["file"]))]
  expect(kept).toEqual([true, true, true, undefined, undefined])
  answer()
  await Promise.all(writes)
  await write("x".repeat(5_000))
  expect(kept.at(-1)).toBe(true)
})

/** What is shown when a mutation fails after its button was left, or not. */
async function failed(options: { onError?: () => void }, leave: boolean) {
  const shown: unknown[] = []
  const client = new QueryClient({ mutationCache: mutationsThatSpeakUp((error) => shown.push(error)) })
  let refuse = (_: Error) => {}
  const observer = new MutationObserver(client, {
    mutationFn: () => new Promise<void>((_, reject) => (refuse = reject)),
    ...options,
  })
  const unsubscribe = observer.subscribe(() => {})
  const done = observer.mutate().catch(() => {})
  await Promise.resolve()
  if (leave) unsubscribe()
  refuse(new Error("refused"))
  await done
  return shown.length
}

test("a failure nobody is there to see is shown where the person is now", async () => {
  expect(await failed({}, true)).toBe(1)
  expect(await failed({}, false)).toBe(0) // its own button says it
  expect(await failed({ onError: () => {} }, true)).toBe(0) // it says it itself
})
