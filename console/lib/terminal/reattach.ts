import type { TerminalCore } from "@wterm/core"

/** How an `attached` event changes the page: a resumed reattach keeps the screen and replays what it missed; any
 *  other attach resets to the host's screen, and `gap` says it fell back past compacted output (marker drawn). */
export function attachOutcome(event: { resumed?: boolean; gap?: boolean }) {
  return { keepScreen: event.resumed === true, replay: event.resumed === true, gap: event.gap === true }
}

/** Applies an `attached` event's screen: a resumed reattach keeps the page's screen and cursor (its missed output
 *  follows as output events) but takes back the host's size at the page's sequence (`hostSize`; the page may have fit
 *  itself while the connection was dead), so the replay wraps as the host wrote it; any other attach resets the page
 *  to the host's screen at its boundary. Returns the replay's end while it is still to come: the page holds its own
 *  fit until then, so no resize lands between replayed rows. */
export function applyAttachedScreen(
  event: { resumed?: boolean; screen?: Uint8Array; screen_sequence?: string },
  hostSize: TerminalSize,
  displaySequence: string | null,
  terminal: { cols: number; rows: number; resize(columns: number, rows: number): void },
  reset: (screen: Uint8Array, sequence: string) => void,
): string | null {
  if (event.resumed !== true) {
    reset(event.screen ?? new Uint8Array(), event.screen_sequence ?? "")
    return null
  }
  if (terminal.cols !== hostSize.columns || terminal.rows !== hostSize.rows)
    terminal.resize(hostSize.columns, hostSize.rows)
  const end = event.screen_sequence ?? ""
  return /^\d+$/.test(end) && displaySequence !== null && BigInt(end) > BigInt(displaySequence) ? end : null
}

export type TerminalSize = { columns: number; rows: number }

/**
 * The size a screen from the machine is drawn for: it starts with the resize request (manager_attach.go). The
 * `columns` and `rows` beside a screen sent again on one connection are those of its first attach (the worker keeps
 * them), and a screen drawn at them lands wrong, with the page taking itself for sized by another window.
 */
export function screenSize(screen: unknown): TerminalSize | null {
  if (!(screen instanceof Uint8Array)) return null
  const found = /^\x1b\[8;([1-9]\d{0,2});([1-9]\d{0,2})t/.exec(String.fromCharCode(...screen.subarray(0, 12)))
  return found && Number(found[1]) <= 200 && Number(found[2]) <= 500
    ? { columns: Number(found[2]), rows: Number(found[1]) }
    : null
}

/** Whether no other window is attached that could hold the size: viewers and agents never do (window_size.go). */
export const onlyWindow = (participants: { attachment_id: string; role: string }[] | undefined) =>
  participants !== undefined &&
  participants.filter((one) => one.role !== "viewer" && !one.attachment_id.startsWith("agent_")).length <= 1

export const sameSize = (a: TerminalSize | null, b: TerminalSize | null) =>
  a?.columns === b?.columns && a?.rows === b?.rows

/** Whether a change of this window's size is drawn at once: only while the host has the size this window offered last.
 *  Otherwise another window holds the size, and the page stays at the host's until the host says it changed: rows drawn
 *  at any other size land in the wrong place. */
export const drawsOwnSize = (host: TerminalSize | null, offered: TerminalSize | null) =>
  host !== null && sameSize(host, offered)

/** Whether another window has the size, so this one is drawn at a size that is not its own. */
export const sizedElsewhere = (host: TerminalSize | null, offered: TerminalSize | null) =>
  host !== null && offered !== null && !sameSize(host, offered)

type TextCore = Pick<
  TerminalCore,
  | "getRows"
  | "getCols"
  | "getCell"
  | "getRowMetadata"
  | "getScrollbackCount"
  | "getScrollbackCell"
  | "getScrollbackLineLen"
  | "getScrollbackRowMetadata"
>

function cellText(cell: { char: number; chars?: string; width?: number }) {
  if (cell.width === 0) return ""
  return cell.chars ?? (cell.char ? String.fromCodePoint(cell.char) : " ")
}

/** Scrollback then screen as plain text: one line per row, soft-wrapped rows joined, trailing spaces trimmed. */
export function terminalText(core: TextCore): string {
  const rows: { text: string; wraps: boolean }[] = []
  for (let offset = core.getScrollbackCount() - 1; offset >= 0; offset--) {
    let text = ""
    for (let col = 0; col < core.getScrollbackLineLen(offset); col++)
      text += cellText(core.getScrollbackCell(offset, col))
    rows.push({ text, wraps: core.getScrollbackRowMetadata?.(offset)?.wrapsToNext ?? false })
  }
  for (let row = 0; row < core.getRows(); row++) {
    let text = ""
    for (let col = 0; col < core.getCols(); col++) text += cellText(core.getCell(row, col))
    rows.push({ text, wraps: core.getRowMetadata?.(row)?.wrapsToNext ?? false })
  }
  const lines: string[] = []
  let line = ""
  for (const row of rows) {
    line += row.text
    if (row.wraps) continue
    lines.push(line.replace(/ +$/, ""))
    line = ""
  }
  if (line) lines.push(line.replace(/ +$/, ""))
  return lines.join("\n")
}
