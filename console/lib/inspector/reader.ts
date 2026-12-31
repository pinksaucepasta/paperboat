import { InspectorError } from "@/lib/inspector/channel"
import type { Capture, Page } from "@/lib/inspector/feed"

const MAX_KEPT = 500

/**
 * The list as read from the machine, page by page: oldest first, from the last record seen (the cursor is a record's
 * id). Records are kept by id, so reconnects and overlapping reads never list one twice.
 */
export class CaptureReader {
  /** Counts the times the list was emptied: what was asked for before the last one is dropped. */
  generation = 0
  private records = new Map<string, Capture>()
  private cursor = ""
  private busy = false
  /** While reading again from the start: what the machine still has. */
  private seen?: Set<string>

  constructor(private readonly show: (records: Map<string, Capture>) => void) {}

  private set(records: Map<string, Capture>) {
    this.records = records
    this.show(records)
  }

  merge(page: Capture[]) {
    const next = new Map(this.records)
    for (const record of page) next.set(record.id, record)
    // Bounded: the machine keeps 500 per route; drop the oldest beyond that here too.
    while (next.size > MAX_KEPT) next.delete(next.keys().next().value!)
    this.set(next)
  }

  /** A record read again; one that left the list meanwhile stays away. */
  update(record: Capture) {
    if (this.records.has(record.id)) this.merge([record])
  }

  clear() {
    this.generation++
    this.cursor = ""
    this.seen = undefined
    this.set(new Map())
  }

  /** Reads what is new. `held` is asked after each page: one that lands after Pause is dropped and read again later. */
  async poll(list: (cursor: string) => Promise<Page>, held: () => boolean, onPage: (page: Page | "off") => void) {
    if (this.busy || held()) return
    this.busy = true
    const { generation } = this
    try {
      for (let pages = 0; pages < 10; pages++) {
        const page = await list(this.cursor)
        if (held() || generation !== this.generation) return
        onPage(page)
        if (page.records.length) {
          this.cursor = page.records[page.records.length - 1].id
          for (const record of page.records) this.seen?.add(record.id)
          this.merge(page.records)
        }
        if (page.next_cursor) continue
        const { seen } = this
        this.seen = undefined
        if (seen) this.set(new Map([...this.records].filter(([id]) => seen.has(id))))
        return
      }
    } catch (error) {
      // Channel failures show as the channel's phase; the next tick retries.
      if (!(error instanceof InspectorError) || generation !== this.generation) return
      // No capture was ever turned on, or everything was deleted: the machine has none of the rows.
      if (error.code === "inspector_not_enabled") {
        onPage("off")
        this.clear()
      }
      // The cursor's record is gone (pushed out, deleted, or the machine restarted): read all again, then drop the rest.
      if (error.code === "invalid_inspector_request") {
        this.cursor = ""
        this.seen = new Set()
      }
    } finally {
      this.busy = false
    }
  }
}
