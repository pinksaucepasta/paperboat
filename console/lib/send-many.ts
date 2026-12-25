/** How many machines one send uploads to at the same time: what a machine itself does with the Inbox files it sends. */
export const sendsAtOnce = 4

/**
 * Runs `send` for every item, at most `limit` at a time and one at a time for items with the same `through` (the machine
 * that takes the files first, which accepts few uploads at once). `send` must not reject.
 */
export async function sendToEach<T>(
  items: T[],
  through: (item: T) => string,
  send: (item: T, index: number) => Promise<void>,
  limit = sendsAtOnce,
) {
  const waiting = items.map((item, index) => ({ item, index, via: through(item) }))
  const busy = new Set<string>()
  await new Promise<void>((resolve) => {
    const next = () => {
      if (!waiting.length && !busy.size) return resolve()
      while (busy.size < limit) {
        const at = waiting.findIndex(({ via }) => !busy.has(via))
        if (at < 0) return
        const [{ item, index, via }] = waiting.splice(at, 1)
        busy.add(via)
        void send(item, index).finally(() => {
          busy.delete(via)
          next()
        })
      }
    }
    next()
  })
}

type Choosable = { id: string; label: string; tags?: string[] }

/** What the picker lists: the entries with every tag that is on and the typed words in their name or ID. */
export function narrowed<T extends Choosable>(entries: T[], tags: string[], search: string): T[] {
  const words = search.trim().toLowerCase()
  return entries.filter(
    (entry) =>
      tags.every((tag) => entry.tags?.includes(tag)) && `${entry.label}\n${entry.id}`.toLowerCase().includes(words),
  )
}

/** The tags the entries have, by name. */
export const tagsOf = (entries: Choosable[]) => [...new Set(entries.flatMap((entry) => entry.tags ?? []))].sort()
