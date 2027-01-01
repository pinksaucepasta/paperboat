"use client"

import { json } from "@codemirror/lang-json"
import { HighlightStyle, syntaxHighlighting } from "@codemirror/language"
import { EditorState, RangeSetBuilder } from "@codemirror/state"
import { Decoration, EditorView, ViewPlugin, type DecorationSet, type ViewUpdate } from "@codemirror/view"
import { tags } from "@lezer/highlight"
import CodeMirror from "@uiw/react-codemirror"
import { useState } from "react"

const mix = (color: string) => `color-mix(in oklab, ${color} 60%, var(--foreground))`

// The same colours as the console's other code (code-view.tsx), from its variables, so light and dark need nothing more.
const colours = syntaxHighlighting(
  HighlightStyle.define([
    { tag: tags.propertyName, color: mix("var(--brand)") },
    { tag: tags.string, color: mix("var(--success)") },
    { tag: [tags.number, tags.bool, tags.null], color: mix("var(--warning)") },
    { tag: [tags.punctuation, tags.separator, tags.bracket], color: "var(--muted-foreground)" },
  ]),
)
const look = EditorView.theme({
  "&": { fontSize: "12px", backgroundColor: "transparent", color: "var(--foreground)" },
  "&.cm-focused": { outline: "none" },
  ".cm-scroller": { fontFamily: "var(--font-jetbrains-mono)", lineHeight: "20px", maxHeight: "50vh" },
  ".cm-content": { padding: "6px 0", caretColor: "var(--foreground)" },
  ".cm-line": { padding: "0 10px" },
  ".cm-cursor": { borderLeftColor: "var(--foreground)" },
  "&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground": {
    backgroundColor: "color-mix(in oklab, var(--ring) 30%, transparent)",
  },
  ".cm-changed-line": { backgroundColor: "color-mix(in oklab, var(--ring) 22%, transparent)" },
})

const changed = Decoration.line({ class: "cm-changed-line" })

/** Marks the lines in view that the captured text doesn't have. */
function changedLines(original: string, separator: string) {
  const known = new Set(original.split(separator))
  const marks = ({ state, visibleRanges }: EditorView): DecorationSet => {
    const found = new RangeSetBuilder<Decoration>()
    let last = -1
    for (const { from, to } of visibleRanges)
      for (let at = from; at <= to;) {
        const line = state.doc.lineAt(at)
        if (line.from > last && !known.has(line.text)) found.add(line.from, line.from, changed)
        last = line.from
        at = line.to + 1
      }
    return found.finish()
  }
  return ViewPlugin.fromClass(
    class {
      decorations: DecorationSet
      constructor(view: EditorView) {
        this.decorations = marks(view)
      }
      update(update: ViewUpdate) {
        if (update.docChanged || update.viewportChanged) this.decorations = marks(update.view)
      }
    },
    { decorations: (plugin) => plugin.decorations },
  )
}

/** A text editor that marks what differs from `original`. `initial` is only what it starts with; it keeps its own text. */
export default function InspectorEditor({
  label,
  initial,
  original,
  highlight,
  onChange,
}: {
  label: string
  initial: string
  original: string
  highlight: boolean
  onChange: (text: string) => void
}) {
  const [start] = useState(() => {
    // Line ends are part of a body (multipart needs CRLF): split at the ones it has, and join with them again.
    const separator = original.includes("\r\n") ? "\r\n" : "\n"
    return {
      value: initial,
      extensions: [
        ...(highlight ? [json()] : []),
        colours,
        look,
        EditorView.lineWrapping,
        EditorState.lineSeparator.of(separator),
        changedLines(original, separator),
        EditorView.contentAttributes.of({ "aria-label": label, spellcheck: "false", autocapitalize: "off" }),
      ],
    }
  })
  return (
    <CodeMirror
      className="overflow-hidden rounded-md border border-input bg-input/20 focus-within:border-ring focus-within:ring-2 focus-within:ring-ring/30 dark:bg-input/30"
      value={start.value}
      extensions={start.extensions}
      theme="none"
      // Tab leaves the editor, as it leaves every other field.
      indentWithTab={false}
      basicSetup={{
        lineNumbers: false,
        foldGutter: false,
        highlightActiveLine: false,
        highlightActiveLineGutter: false,
        autocompletion: false,
        syntaxHighlighting: false,
        drawSelection: true,
      }}
      onChange={(_, update) => onChange(update.state.sliceDoc())}
    />
  )
}
