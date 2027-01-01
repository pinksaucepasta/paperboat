import { expect, test } from "bun:test"
import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { follow } from "@/components/server-data"

/* What the server had not answered when it sent the page: the browser waits for that answer instead of asking again. */

const key = ["machines", "personal"]
const moment = () => new Promise((done) => setTimeout(done, 10))

function page(value: Promise<unknown>) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  let asked = 0
  follow(client, { key, value })
  const observer = new QueryObserver(client, {
    queryKey: key,
    queryFn: () => Promise.resolve(`asked ${++asked}`),
    staleTime: 10_000,
  })
  observer.subscribe(() => {})
  return { result: () => observer.getCurrentResult(), asked: () => asked }
}

test("the server's late answer fills the page, and the browser asks for nothing", async () => {
  let answer = (_: unknown) => {}
  const { result, asked } = page(new Promise((done) => (answer = done)))
  await moment()
  expect(result().isPending).toBe(true)
  answer("from the server")
  await moment()
  expect(result().data).toBe("from the server")
  expect(asked()).toBe(0)
})

test("without an answer the browser asks itself, once, and no error shows", async () => {
  for (const value of [() => Promise.resolve(undefined), () => Promise.reject(new Error("the connection broke"))]) {
    const { result, asked } = page(value())
    await moment()
    expect(result().data).toBe("asked 1")
    expect(result().error).toBeNull()
    expect(asked()).toBe(1)
  }
})

test("an answer that is there already, without data, does not leave the page waiting", async () => {
  // As React hands it over: `then` calls back at once.
  const there = { then: (done: (data: unknown) => void) => done(undefined) } as unknown as Promise<unknown>
  const { result } = page(there)
  await moment()
  expect(result().data).toBe("asked 1")
})
