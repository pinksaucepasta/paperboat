import type { WTerm } from "@wterm/dom"

/**
 * The keyboard for the terminal in `host`. Focusing a textarea drops the page's selection, so text selected there is
 * selected again: it stays while the terminal has the keyboard, as in xterm.js.
 */
export function focusTerminal(host: HTMLElement) {
  const textarea = host.querySelector("textarea")
  const selection = window.getSelection()
  if (!textarea || !selection || selection.isCollapsed || !host.contains(selection.anchorNode))
    return textarea?.focus({ preventScroll: true })
  const { anchorNode, anchorOffset, focusNode, focusOffset } = selection
  textarea.focus({ preventScroll: true })
  selection.setBaseAndExtent(anchorNode!, anchorOffset, focusNode!, focusOffset)
}

/**
 * The keys of a terminal with selected text. A key typed or pasted ends the selection, as in xterm.js.
 *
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
    const mac = /^Mac/i.test(navigator.platform)
    const control = event.ctrlKey && !event.metaKey && !event.altKey
    const ours = control && (key === "c" || (key === "v" && mac && !event.shiftKey))
    // Not a key held on the way to another, nor one of the browser's own (Cmd, Ctrl+Insert), which leave the selection.
    const held = /^(control|shift|alt|altgraph|meta|capslock)$/.test(key)
    if (!ours && (held || (event.metaKey && key !== "v") || (event.ctrlKey && key === "insert"))) return
    const term = terminal()
    const inside = host.contains(event.target as Node)
    // A field elsewhere on the page keeps its own keys.
    if (!term || (!inside && event.target !== document.body)) return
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
      // The browser pastes where the page's selection is, so the textarea's caret is put back.
      textarea?.setSelectionRange(textarea.value.length, textarea.value.length)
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
      if (selected) {
        unselect()
        focus()
      }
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
