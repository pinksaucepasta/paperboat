import type { TerminalCore } from "@wterm/core"

/** How an `attached` event changes the page: a resumed reattach keeps the screen and replays what it missed; any
 *  other attach resets to the host's screen, and `gap` says it fell back past compacted output (marker drawn). */
export function attachOutcome(event: { resumed?: boolean; gap?: boolean }) {
  return { keepScreen: event.resumed === true, replay: event.resumed === true, gap: event.gap === true }
}

/** Applies an `attached` event's screen: a resumed reattach keeps the page's screen and cursor (its missed output
 *  follows as output events); any other attach resets the page to the host's screen at its boundary. */
export function applyAttachedScreen(
  event: { resumed?: boolean; screen?: Uint8Array; screen_sequence?: string },
  reset: (screen: Uint8Array, sequence: string) => void,
) {
  if (event.resumed !== true) reset(event.screen ?? new Uint8Array(), event.screen_sequence ?? "")
}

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
