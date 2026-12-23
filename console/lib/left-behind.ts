import { MutationCache } from "@tanstack/react-query"

/*
 * A change somebody made just before leaving the page. Going to another page of the console, it runs on; closing the tab,
 * reloading or typing an address, the browser drops it unless the request is marked `keepalive`.
 */

/** Browsers refuse more than 64 KiB of keepalive bodies at once, so a batch of larger writes goes without. */
const keepAliveChars = 16_000
let underway = 0

/** Runs `write` so that it reaches the server also when the page is left meanwhile. */
export async function outlivingThePage<T>(init: RequestInit, write: (init: RequestInit) => Promise<T>): Promise<T> {
  const size = init.body == null ? 0 : typeof init.body === "string" ? init.body.length : Infinity
  if (underway + size > keepAliveChars) return write(init)
  underway += size
  try {
    return await write({ ...init, keepalive: true })
  } finally {
    underway -= size
  }
}

/**
 * The mutations of the console. Most say what went wrong beside their button; when that button is gone by then, `show`
 * says it wherever the person is now. A mutation with its own `onError` does so itself.
 */
export function mutationsThatSpeakUp(show: (error: unknown) => void): MutationCache {
  const watchers = new WeakMap<object, Set<object>>()
  const cache = new MutationCache({
    onError: (error, _variables, _result, mutation) => {
      if (!mutation.options.onError && !watchers.get(mutation)?.size) show(error)
    },
  })
  cache.subscribe((event) => {
    if (event.type === "observerAdded")
      watchers.set(event.mutation, (watchers.get(event.mutation) ?? new Set()).add(event.observer))
    if (event.type === "observerRemoved") watchers.get(event.mutation)?.delete(event.observer)
  })
  return cache
}
