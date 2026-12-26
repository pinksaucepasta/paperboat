import type { WTerm } from "@wterm/dom"

/**
 * Ctrl+C is the shell's interrupt. The renderer takes it for Copy when text is selected anywhere on the page, and on a
 * Mac too, where Copy is Cmd+C. Here only what is selected in this terminal counts, and it is copied once, as in Windows
 * Terminal; Ctrl+Shift+C always copies. On a Mac, Ctrl+C and Ctrl+V are the shell's.
 *
 * For the window's capture phase, which runs before the renderer's own listener, and also sees the keys of a terminal
 * whose selection took the focus to the page.
 */
export function copyKeys(host: HTMLElement, terminal: () => WTerm | null, send: (data: Uint8Array) => void) {
  return (event: KeyboardEvent) => {
    const key = event.key.toLowerCase()
    if (!event.ctrlKey || event.metaKey || event.altKey || (key !== "c" && key !== "v")) return
    const term = terminal()
    const inside = host.contains(event.target as Node)
    // A field elsewhere on the page keeps its own keys.
    if (!term || (!inside && event.target !== document.body)) return
    // The renderer answers null for a selection it cannot take itself, which the browser still copies.
    const marked = window.getSelection()
    const own = !!marked && !marked.isCollapsed && host.contains(marked.anchorNode) && host.contains(marked.focusNode)
    const selected = own || term.getSelectionText() !== null
    if (!inside && !selected) return
    const mac = /^Mac/i.test(navigator.platform)
    const focus = () => host.querySelector("textarea")?.focus()
    const unselect = () => {
      term.clearSelection()
      const page = window.getSelection()
      if (page && !page.isCollapsed) page.removeAllRanges()
    }
    const swallow = () => {
      event.preventDefault()
      event.stopPropagation()
    }
    // What the shell gets when the renderer would not give it: the control character of the letter.
    const toShell = () => {
      swallow()
      unselect()
      focus()
      send(new Uint8Array([key.charCodeAt(0) - 96]))
    }
    if (key === "v") {
      if (mac && !event.shiftKey) toShell()
      return
    }
    if (event.shiftKey) {
      if (mac) return
      swallow()
      if (selected) document.execCommand("copy")
      return
    }
    if (selected && !mac) {
      // The browser copies now; then the selection goes, so that the next Ctrl+C interrupts.
      window.setTimeout(() => {
        unselect()
        focus()
      })
      return
    }
    if (!inside) return toShell()
    // Nothing is left that the renderer would copy, so it encodes the key for the shell.
    unselect()
  }
}
