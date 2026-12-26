import type { WTerm } from "@wterm/dom"

/**
 * The keys of a terminal with selected text. Selecting with the mouse leaves the keyboard on the page, so the next key
 * gives it back to the terminal.
 *
 * Ctrl+C is the shell's interrupt. The renderer takes it for Copy when text is selected anywhere on the page, and on a
 * Mac too, where Copy is Cmd+C. Here only what is selected in this terminal counts, and it is copied once, as in Windows
 * Terminal; Ctrl+Shift+C always copies. On a Mac, Ctrl+C and Ctrl+V are the shell's.
 *
 * For the window's capture phase, which runs before the renderer's own listener.
 */
export function copyKeys(host: HTMLElement, terminal: () => WTerm | null, send: (data: Uint8Array) => void) {
  return (event: KeyboardEvent) => {
    const key = event.key.toLowerCase()
    const mac = /^Mac/i.test(navigator.platform)
    const control = event.ctrlKey && !event.metaKey && !event.altKey
    const ours = control && (key === "c" || (key === "v" && mac && !event.shiftKey))
    const term = terminal()
    const inside = host.contains(event.target as Node)
    // A field elsewhere on the page keeps its own keys.
    if (!term || (inside ? !ours : event.target !== document.body)) return
    // The renderer answers null for a selection it cannot take itself, which the browser still copies.
    const marked = window.getSelection()
    const own = !!marked && !marked.isCollapsed && host.contains(marked.anchorNode) && host.contains(marked.focusNode)
    const selected = own || term.getSelectionText() !== null
    if (!inside && !selected) return
    const textarea = host.querySelector("textarea")
    const focus = () => textarea?.focus()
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
    if (!ours) {
      // Not a key held on the way to another, the browser's own (Cmd, Ctrl+Insert) or one already taken.
      const kept = /^(Control|Shift|Alt|AltGraph|Meta|CapsLock)$/.test(event.key) || (event.metaKey && key !== "v")
      if (kept || (event.ctrlKey && key === "insert") || event.defaultPrevented) return
      focus()
      // The renderer gets the key as if it had had the focus; what it leaves, such as a paste, the browser does there.
      if (textarea && document.activeElement === textarea)
        if (!textarea.dispatchEvent(new KeyboardEvent(event.type, event))) swallow()
      return
    }
    if (key === "v") return toShell()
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
